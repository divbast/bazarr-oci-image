// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package probe is the image's health check: Bazarr answers its ping, at
// its base URL, and listens on every address, so the container's port
// reaches it.
//
// It follows no redirect, and reports one as the status it is: Bazarr
// redirects a path it does not know to its base URL, and a check that
// followed it would pass on whatever answered there.
package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"syscall"
	"time"
)

// Pong is what Bazarr's ping answers: a JSON object whose one member is
// status, the string OK. Bazarr writes it with Python's json.dumps, as
// {"status": "OK"} and a newline, so it is read as JSON, not compared as
// bytes.
const Pong = `{"status":"OK"}`

// shown is how much of an answer that is not Pong an error line quotes.
const shown = 128

// pingPath is Bazarr's ping, after its base URL. It needs no API key.
const pingPath = "/api/system/ping"

// Options say where Bazarr is, and how long it has to answer.
type Options struct {
	// Origin is Bazarr's address from inside the container,
	// http://127.0.0.1:8080.
	Origin string
	// BaseURL is the base URL Bazarr serves under: "" or /x.
	BaseURL string
	Within  time.Duration
	// Port, when not 0, is the port Bazarr must listen on on every
	// address, as the network namespace that Proc, /proc, describes.
	Port int
	Proc string
}

// Probe asks Bazarr for GET <BaseURL>/api/system/ping, and returns 0 when
// it answers 200 with Pong and, with o.Port set, listens on that
// port on every address, printing nothing. Otherwise it prints one
// "ping: <reason>" or "listen: <reason>" line to stderr, which is the only
// record of why, and returns 1. A ping refused because Bazarr listens on
// another address alone, which a config.yaml carried over from another
// install can make it do, is the listen line, which says what to change.
func Probe(ctx context.Context, o Options, stderr io.Writer) int {
	// A failed write to stderr leaves nowhere better to report it.
	if err := ping(ctx, o); err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) && o.Port != 0 {
			if lerr := listening(o.Proc, o.Port); errors.Is(lerr, errNotEveryAddress) {
				_, _ = fmt.Fprintln(stderr, "listen:", lerr)
				return 1
			}
		}
		_, _ = fmt.Fprintln(stderr, "ping:", err)
		return 1
	}
	if o.Port == 0 {
		return 0
	}
	if err := listening(o.Proc, o.Port); err != nil {
		_, _ = fmt.Fprintln(stderr, "listen:", err)
		return 1
	}
	return 0
}

func ping(ctx context.Context, o Options) error {
	u, err := url.Parse(o.Origin)
	if err != nil {
		return err
	}
	u.Path = o.BaseURL + pingPath
	ctx, cancel := context.WithTimeout(ctx, o.Within)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return err
	}
	resp, err := noRedirects.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // read-only, so nothing to lose
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	if err != nil {
		return fmt.Errorf("GET %s: reading the answer: %w", u.Path, err)
	}
	if resp.StatusCode != http.StatusOK || !pong(body) {
		return fmt.Errorf("GET %s answered %d %s, want 200 %s", u.Path, resp.StatusCode, quote(body), Pong)
	}
	return nil
}

// pong reports whether body is Pong as JSON: an object with exactly one
// member, status, whose value is the string OK, and nothing after it.
// Read token by token, so a member given twice counts as two.
func pong(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	if k, err := dec.Token(); err != nil || k != "status" {
		return false
	}
	if v, err := dec.Token(); err != nil || v != "OK" {
		return false
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return false
	}
	_, err := dec.Token()
	return errors.Is(err, io.EOF)
}

// quote is body as a Go string, its first shown bytes alone when it is
// longer, then an ellipsis.
func quote(body []byte) string {
	if len(body) <= shown {
		return fmt.Sprintf("%q", body)
	}
	return fmt.Sprintf("%q…", body[:shown])
}

// noRedirects reports a redirect as its status instead of following it.
//
// It has a transport of its own, which keeps no connection open between
// requests. Go puts the connection of an answer with no body, such as a
// redirect, back in its pool of idle connections before it hands that
// answer over; whoever closes that pool's idle connections then fails a
// request that was answered. http.DefaultTransport's pool is the whole
// process's, and httptest.Server.Close closes it. The probe sends one
// request, once, to loopback: it has no use for a pool.
var noRedirects = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport:     &http.Transport{DisableKeepAlives: true},
}
