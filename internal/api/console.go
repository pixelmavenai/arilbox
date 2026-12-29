package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"

	"github.com/coder/websocket"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
)

// Console protocol (SPEC §7.3): binary frames carry terminal bytes in both
// directions; the client sends text frames {"type":"resize","cols":N,"rows":N}.
const (
	consoleReadLimit = 64 << 10 // largest client frame
	consoleChunk     = 32 << 10 // largest server frame
	maxTermDim       = 1000
)

type resizeMessage struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// termDim parses an optional terminal dimension query parameter.
func termDim(r *http.Request, key string, def uint16) (uint16, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxTermDim {
		return 0, fmt.Errorf("%w: %s must be 1-%d", errBadRequest, key, maxTermDim)
	}
	return uint16(n), nil
}

// handleContainerConsole serves GET /api/v1/containers/{name}/console as a
// WebSocket. Browsers cannot send the CSRF header on a WebSocket, so the
// handshake must come from the same origin (checked by websocket.Accept:
// Origin host must equal Host) besides the SameSite=Strict session cookie.
func (s *Server) handleContainerConsole(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	cols, err := termDim(r, "cols", 80)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	rows, err := termDim(r, "rows", 24)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	sess, _ := sessionFrom(r.Context())
	// Open the shell first so "not found" or "not running" are normal JSON
	// errors instead of a failed handshake.
	con, err := s.containers.Console(r.Context(), name, arilxc.TermSize{Cols: cols, Rows: rows})
	if err != nil {
		s.recordAuditToken(r, sess.user.Username, sess.apiToken, "container.console", name.String(), statusOf(err))
		s.writeError(w, r, err)
		return
	}
	defer func() { _ = con.Close() }()

	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		// Accept has written the response (403 for a foreign Origin).
		s.recordAuditToken(r, sess.user.Username, sess.apiToken, "container.console", name.String(), http.StatusForbidden)
		s.log.WarnContext(r.Context(), "console handshake refused", slog.String("request_id", requestIDFrom(r.Context())),
			slog.String("error", err.Error()))
		return
	}
	s.recordAuditToken(r, sess.user.Username, sess.apiToken, "container.console", name.String(), http.StatusSwitchingProtocols)
	ws.SetReadLimit(consoleReadLimit)
	s.pumpConsole(r.Context(), ws, con)
}

// statusOf returns the HTTP status writeError would use for err.
func statusOf(err error) int {
	ae, _ := classify(err)
	return ae.Status
}

// pumpConsole copies between the WebSocket and the console until either side
// ends; both copy goroutines have finished when it returns.
//
//   - Shell exits: the output side sends a normal close frame, which ends the
//     input side's Read.
//   - Client leaves: the input side's Read fails and it closes the console,
//     which ends the output side's Read.
//   - ctx cancelled (daemon stopping): the library closes the connection,
//     which ends both.
func (s *Server) pumpConsole(ctx context.Context, ws *websocket.Conn, con arilxc.Console) {
	var wg sync.WaitGroup

	// Shell output -> browser.
	wg.Go(func() {
		buf := make([]byte, consoleChunk)
		for {
			n, err := con.Read(buf)
			if n > 0 {
				if werr := ws.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					_ = con.Close()
					return
				}
			}
			if err != nil {
				_ = ws.Close(websocket.StatusNormalClosure, "shell exited")
				return
			}
		}
	})

	// Browser -> shell.
	wg.Go(func() {
		defer func() { _ = con.Close() }()
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			switch typ {
			case websocket.MessageBinary:
				if _, err := con.Write(data); err != nil {
					return
				}
			case websocket.MessageText:
				var m resizeMessage
				if err := json.Unmarshal(data, &m); err != nil || m.Type != "resize" ||
					m.Cols < 1 || m.Cols > maxTermDim || m.Rows < 1 || m.Rows > maxTermDim {
					continue // ignore malformed control messages
				}
				if err := con.Resize(arilxc.TermSize{Cols: uint16(m.Cols), Rows: uint16(m.Rows)}); err != nil {
					s.log.DebugContext(ctx, "console resize failed", slog.String("error", err.Error()))
				}
			}
		}
	})

	wg.Wait()
	_ = ws.CloseNow()
}

type logResponse struct {
	Lines []string `json:"lines"`
}

// handleContainerLog serves GET /api/v1/containers/{name}/log?lines=N: the
// tail of the container's LXC log (plain text lines; render as text).
func (s *Server) handleContainerLog(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	n := 200
	if v := r.URL.Query().Get("lines"); v != "" {
		if n, err = strconv.Atoi(v); err != nil || n < 1 || n > 1000 {
			s.writeError(w, r, fmt.Errorf("%w: lines must be 1-1000", errBadRequest))
			return
		}
	}
	lines, err := s.containers.Log(r.Context(), name, n)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, logResponse{Lines: lines})
}
