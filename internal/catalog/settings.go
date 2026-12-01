package catalog

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

// ResolveSettings checks install settings against the manifest and returns
// every setting's value as text: given values, then defaults; empty secrets
// with generate get a random value. Unknown keys and missing required
// values are errors. Error texts never contain values.
func ResolveSettings(m *Manifest, input map[string]any) (map[string]string, error) {
	known := map[string]Setting{}
	for _, s := range m.Settings {
		known[s.Key] = s
	}
	var unknown []string
	for k := range input {
		if _, ok := known[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, fmt.Errorf("%w: unknown settings %s", ErrInvalidSettings, strings.Join(unknown, ", "))
	}
	out := map[string]string{}
	for _, s := range m.Settings {
		v, given := input[s.Key]
		if given && v != nil {
			str, err := settingValue(s, v)
			if err != nil {
				return nil, fmt.Errorf("%w: %s %v", ErrInvalidSettings, s.Key, err)
			}
			if str != "" || s.Type != SettingSecret || !s.Generate {
				out[s.Key] = str
				continue
			}
		}
		switch {
		case s.Generate:
			out[s.Key] = randomSecret()
		case s.Default != nil:
			str, _ := settingValue(s, s.Default) // validated with the manifest
			out[s.Key] = str
		case s.Required:
			return nil, fmt.Errorf("%w: %s is required", ErrInvalidSettings, s.Key)
		default:
			out[s.Key] = ""
		}
	}
	for _, s := range m.Settings {
		if s.Required && out[s.Key] == "" {
			return nil, fmt.Errorf("%w: %s is required", ErrInvalidSettings, s.Key)
		}
	}
	return out, nil
}

// randomSecret returns 32 random hex characters (128 bits).
func randomSecret() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails (Go 1.24+)
	return hex.EncodeToString(b[:])
}

// IsSecret reports whether key is a secret setting of m.
func (m *Manifest) IsSecret(key string) bool {
	for _, s := range m.Settings {
		if s.Key == key {
			return s.Type == SettingSecret
		}
	}
	return false
}
