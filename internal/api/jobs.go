package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pixelmavenai/arilbox/internal/jobs"
)

const (
	defaultJobLimit = 50
	maxJobLimit     = 200
)

type jobStepResponse struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	Status     string     `json:"status"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Log        []string   `json:"log"`
}

type jobErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Step    string `json:"step,omitempty"`
}

type jobResponse struct {
	ID         string            `json:"id"`
	Kind       string            `json:"kind"`
	Target     string            `json:"target"`
	Status     string            `json:"status"`
	Steps      []jobStepResponse `json:"steps"`
	Error      *jobErrorResponse `json:"error"`
	CreatedAt  time.Time         `json:"created_at"`
	StartedAt  *time.Time        `json:"started_at"`
	FinishedAt *time.Time        `json:"finished_at"`
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func toJobResponse(j jobs.Job) jobResponse {
	out := jobResponse{
		ID: j.ID, Kind: string(j.Kind), Target: j.Target, Status: string(j.Status),
		Steps:     make([]jobStepResponse, 0, len(j.Steps)),
		CreatedAt: j.CreatedAt.UTC(), StartedAt: utcPtr(j.StartedAt), FinishedAt: utcPtr(j.FinishedAt),
	}
	for _, s := range j.Steps {
		out.Steps = append(out.Steps, jobStepResponse{
			ID: s.ID, Label: s.Label, Status: string(s.Status),
			StartedAt: utcPtr(s.StartedAt), FinishedAt: utcPtr(s.FinishedAt), Log: nonNil(s.Log),
		})
	}
	if j.ErrorCode != "" {
		out.Error = &jobErrorResponse{Code: j.ErrorCode, Message: j.Error, Step: j.ErrorStep}
	}
	return out
}

type jobListResponse struct {
	Jobs []jobResponse `json:"jobs"`
}

// handleJobList serves GET /api/v1/jobs?limit=50 (max 200), newest first.
func (s *Server) handleJobList(w http.ResponseWriter, r *http.Request) {
	limit := defaultJobLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxJobLimit {
			s.writeError(w, r, fmt.Errorf("%w: limit must be 1-%d", errBadRequest, maxJobLimit))
			return
		}
		limit = n
	}
	list, err := s.jobs.List(r.Context(), limit)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := jobListResponse{Jobs: make([]jobResponse, 0, len(list))}
	for _, j := range list {
		out.Jobs = append(out.Jobs, toJobResponse(j))
	}
	s.writeJSON(w, http.StatusOK, out)
}

// pathJobID validates {id} as a UUID; anything else can't be a job.
func pathJobID(r *http.Request) (string, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return "", fmt.Errorf("%w: %q", jobs.ErrNotFound, r.PathValue("id"))
	}
	return id.String(), nil
}

// handleJobGet serves GET /api/v1/jobs/{id}.
func (s *Server) handleJobGet(w http.ResponseWriter, r *http.Request) {
	id, err := pathJobID(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	j, err := s.jobs.Get(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, toJobResponse(j))
}

// handleJobEvents serves GET /api/v1/jobs/{id}/events as Server-Sent Events.
// Each event carries id: <seq>, event: <type> and a JSON data line; clients
// resume with Last-Event-ID (or ?after=<seq>). The stream ends after
// job_finished. Comment lines are sent as heartbeats.
func (s *Server) handleJobEvents(w http.ResponseWriter, r *http.Request) {
	id, err := pathJobID(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	var after int64
	for _, v := range []string{r.Header.Get("Last-Event-ID"), r.URL.Query().Get("after")} {
		if v == "" {
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			s.writeError(w, r, fmt.Errorf("%w: Last-Event-ID / after must be a non-negative integer", errBadRequest))
			return
		}
		after = n
		break
	}
	// Fail with a normal JSON error before starting the stream.
	if _, err := s.jobs.Get(r.Context(), id); err != nil {
		s.writeError(w, r, err)
		return
	}

	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	var mu sync.Mutex // serializes writes from Follow and the heartbeat
	write := func(b []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if _, err := w.Write(b); err != nil {
			return err
		}
		return rc.Flush()
	}
	if err := write([]byte(": stream start\n\n")); err != nil {
		return
	}

	ctx := r.Context()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(s.sseHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if write([]byte(": heartbeat\n\n")) != nil {
					return
				}
			}
		}
	})
	err = s.jobs.Follow(ctx, id, after, func(e jobs.Event) error {
		data, err := json.Marshal(e)
		if err != nil {
			return err
		}
		return write(fmt.Appendf(nil, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, data))
	})
	close(stop)
	wg.Wait()
	if err != nil && !errors.Is(err, ctx.Err()) {
		s.log.WarnContext(ctx, "event stream ended with error",
			"request_id", requestIDFrom(ctx), "job_id", id, "error", err.Error())
	}
}
