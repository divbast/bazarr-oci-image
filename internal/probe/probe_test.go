// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package probe

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// answer is a server that answers GET <baseURL>/api/system/ping with status
// and body, and 404 to every other path, so a probe that drops the base URL
// fails.
func answer(t *testing.T, baseURL string, status int, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != baseURL+"/api/system/ping" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		if status == http.StatusFound {
			w.Header().Set("Location", "/login")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestHealthPing: health is Bazarr's ping answering 200 and a JSON object
// whose one member is status, the string OK, however it is spaced, at
// Bazarr's base URL; anything else is one "ping:" line that says what
// came back.
func TestHealthPing(t *testing.T) {
	t.Parallel()
	const within = 300 * time.Millisecond
	// A port nothing listens on
	closed := func() string {
		l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		_ = l.Close()
		return "http://" + addr
	}
	// A listener that accepts and never answers
	silent := func() string {
		l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				t.Cleanup(func() { _ = c.Close() })
			}
		}()
		return "http://" + l.Addr().String()
	}
	for _, tt := range []struct {
		name, origin, baseURL string
		wantCode              int
		want                  string
	}{
		{"ok", answer(t, "", 200, `{"status":"OK"}`), "", 0, ""},
		{"ok-newline", answer(t, "", 200, "{\"status\":\"OK\"}\n"), "", 0, ""},
		// Bazarr's own form: Python's json.dumps, with its space, and a
		// newline after it
		{"ok-as-bazarr-writes-it", answer(t, "", 200, "{\"status\": \"OK\"}\n"), "", 0, ""},
		{"ok-at-base-url", answer(t, "/bazarr", 200, `{"status":"OK"}`), "/bazarr", 0, ""},
		{"ok-at-base-url-with-space", answer(t, "/a b", 200, `{"status":"OK"}`), "/a b", 0, ""},
		{"base-url-dropped", answer(t, "/bazarr", 200, `{"status":"OK"}`), "", 1, `ping: GET /api/system/ping answered 404 "404 page not found\n", want 200 {"status":"OK"}` + "\n"},
		{"ko", answer(t, "", 200, `{"status":"KO"}`), "", 1, `ping: GET /api/system/ping answered 200 "{\"status\":\"KO\"}", want 200 {"status":"OK"}` + "\n"},
		{"extra-member", answer(t, "", 200, `{"status":"OK","x":1}`), "", 1, `ping: GET /api/system/ping answered 200 "{\"status\":\"OK\",\"x\":1}", want 200 {"status":"OK"}` + "\n"},
		{"member-twice", answer(t, "", 200, `{"status":"KO","status":"OK"}`), "", 1, `ping: GET /api/system/ping answered 200 "{\"status\":\"KO\",\"status\":\"OK\"}", want 200 {"status":"OK"}` + "\n"},
		{"not-an-object", answer(t, "", 200, `["OK"]`), "", 1, `ping: GET /api/system/ping answered 200 "[\"OK\"]", want 200 {"status":"OK"}` + "\n"},
		{"not-a-string", answer(t, "", 200, `{"status":true}`), "", 1, `ping: GET /api/system/ping answered 200 "{\"status\":true}", want 200 {"status":"OK"}` + "\n"},
		{"not-json", answer(t, "", 200, "OK"), "", 1, `ping: GET /api/system/ping answered 200 "OK", want 200 {"status":"OK"}` + "\n"},
		{"trailing-data", answer(t, "", 200, `{"status":"OK"} {}`), "", 1, `ping: GET /api/system/ping answered 200 "{\"status\":\"OK\"} {}", want 200 {"status":"OK"}` + "\n"},
		// A long answer, an HTML page say, is cut short in the line
		{"long", answer(t, "", 200, strings.Repeat("x", 1000)), "", 1, `ping: GET /api/system/ping answered 200 "` + strings.Repeat("x", 128) + `"…, want 200 {"status":"OK"}` + "\n"},
		{"redirect", answer(t, "", 302, ""), "", 1, `ping: GET /api/system/ping answered 302 "", want 200 {"status":"OK"}` + "\n"},
		{"error", answer(t, "", 500, "boom"), "", 1, `ping: GET /api/system/ping answered 500 "boom", want 200 {"status":"OK"}` + "\n"},
		{"refused", closed(), "", 1, "ping: "},
		{"silent", silent(), "", 1, "ping: "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			at := time.Now()
			code := Probe(t.Context(), Options{Origin: tt.origin, BaseURL: tt.baseURL, Within: within}, &stderr)
			took := time.Since(at)
			if code != tt.wantCode {
				t.Errorf("Probe() = %d, want %d; stderr %q", code, tt.wantCode, stderr.String())
			}
			if tt.want == "" && stderr.Len() > 0 || !strings.HasPrefix(stderr.String(), tt.want) {
				t.Errorf("stderr = %q, want it to start %q", stderr.String(), tt.want)
			}
			if n := strings.Count(stderr.String(), "\n"); tt.wantCode == 1 && n != 1 {
				t.Errorf("stderr = %q, %d lines; want one", stderr.String(), n)
			}
			if took > within+time.Second {
				t.Errorf("Probe() took %v, past its budget of %v", took, within)
			}
		})
	}
}
