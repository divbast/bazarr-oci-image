// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"

	"github.com/divbast/ci/harness"
)

// hidden is what a redactor writes in a secret's place.
const hidden = "<secret>"

// redactor is the testing.TB a test runs through, so that nothing it
// prints holds one of its secrets: Bazarr's API key, which every test
// reads from config.yaml once Bazarr has made it, and which every page of
// Bazarr's web UI carries until a login is set. Each secret it hides, and
// each of its pieces (see pieces), becomes <secret> in every message,
// failure and skip, before the test's log has it. The harness prints
// through the same TB: its checks, and its dump of a container's log when
// the test fails, so a secret the image leaked is never printed either.
type redactor struct {
	testing.TB

	mu      sync.Mutex
	secrets []string
}

// redacting returns a redactor for tb, hiding nothing yet.
func redacting(tb testing.TB) *redactor {
	tb.Helper()
	return &redactor{TB: tb}
}

// hide has r replace each of secrets from now on. An empty one is no
// secret, and would replace nothing.
func (r *redactor) hide(secrets ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range secrets {
		if s != "" {
			r.secrets = append(r.secrets, s)
		}
	}
}

// pieces are s, its parts between control and format characters (Cc and
// Cf), and each of those as %q writes it, inside its quotes: a test's
// output can quote a secret, as %q does, and the contract's failing
// records do, which escapes a quote, a backslash and such a character;
// and a program can drop such a character, and then only its parts stay
// as they were.
func pieces(s string) []string {
	split := func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }
	plain := slices.Concat([]string{s}, strings.FieldsFunc(s, split))
	out := slices.Clone(plain)
	for _, p := range plain {
		q := strconv.Quote(p)
		out = append(out, q[1:len(q)-1])
	}
	slices.Sort(out)
	return slices.DeleteFunc(slices.Compact(out), func(p string) bool { return p == "" })
}

// redact returns s with every hidden secret, and each of its pieces,
// replaced by <secret>, the longest first, so that no piece is left
// behind in what a longer one would have covered.
func (r *redactor) redact(s string) string {
	r.mu.Lock()
	all := make([]string, 0, 2*len(r.secrets))
	for _, sec := range r.secrets {
		all = append(all, pieces(sec)...)
	}
	r.mu.Unlock()
	slices.SortFunc(all, func(a, b string) int { return len(b) - len(a) })
	for _, p := range all {
		s = strings.ReplaceAll(s, p, hidden)
	}
	return s
}

// line is args as Log and the rest put them together.
func line(args ...any) string {
	return strings.TrimSuffix(fmt.Sprintln(args...), "\n")
}

func (r *redactor) Log(args ...any) {
	r.Helper()
	r.TB.Log(r.redact(line(args...)))
}

func (r *redactor) Logf(format string, args ...any) {
	r.Helper()
	r.TB.Log(r.redact(fmt.Sprintf(format, args...)))
}

func (r *redactor) Error(args ...any) {
	r.Helper()
	r.TB.Error(r.redact(line(args...)))
}

func (r *redactor) Errorf(format string, args ...any) {
	r.Helper()
	r.TB.Error(r.redact(fmt.Sprintf(format, args...)))
}

func (r *redactor) Fatal(args ...any) {
	r.Helper()
	r.TB.Fatal(r.redact(line(args...)))
}

func (r *redactor) Fatalf(format string, args ...any) {
	r.Helper()
	r.TB.Fatal(r.redact(fmt.Sprintf(format, args...)))
}

func (r *redactor) Skip(args ...any) {
	r.Helper()
	r.TB.Skip(r.redact(line(args...)))
}

func (r *redactor) Skipf(format string, args ...any) {
	r.Helper()
	r.TB.Skip(r.redact(fmt.Sprintf(format, args...)))
}

// recorder is a testing.TB that keeps what reaches its Log, Error and
// Fatal, and stops nothing: what a redactor passes on.
type recorder struct {
	testing.TB

	got []string
}

func (*recorder) Helper() {}

func (r *recorder) Log(args ...any) { r.got = append(r.got, fmt.Sprint(args...)) }

func (r *recorder) Error(args ...any) { r.got = append(r.got, fmt.Sprint(args...)) }

func (r *recorder) Fatal(args ...any) { r.got = append(r.got, fmt.Sprint(args...)) }

// randomHex is n random bytes in hex, as Bazarr makes its API key.
func randomHex(tb testing.TB, n int) string {
	tb.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		tb.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// TestRedactor: every way a test prints, its own messages, the harness's
// checks, and a quoted container log as the harness clips it, reaches the
// test's log with each hidden secret, and each of its pieces, replaced: an
// API key as Bazarr makes one, a part between control characters, and one
// quoted as %q quotes it, as the contract's failing records do. It needs
// no image.
func TestRedactor(t *testing.T) {
	t.Parallel()
	rec := &recorder{TB: t}
	r := redacting(rec)
	key := randomHex(t, 16)
	r.hide(key, "")
	tabbed := randomHex(t, 6) + "\t" + randomHex(t, 6)
	r.hide(tabbed)
	// %q escapes a quote and a backslash, so neither is then as it was
	quoted := randomHex(t, 6) + `"\` + randomHex(t, 6)
	r.hide(quoted)
	escaped := strconv.Quote(quoted)
	page := `window.Bazarr = JSON.parse(` + "`" + `{"apiKey": "` + key + `", "baseUrl": ""}` + "`" + `);`

	r.Logf("read %s", key)
	r.Log("read", tabbed)
	r.Errorf("the page: %s", harness.Clip(page))
	r.Fatalf("the log of container c:\n%s\n%s", page, tabbed)
	r.Errorf("found %q", quoted)
	harness.NewChecks(r).True("a check", false, "found "+key)
	harness.Contains(r, "the page holds it", "absent", page)

	got := strings.Join(rec.got, "\n")
	for _, p := range slices.Concat(pieces(key), pieces(tabbed), []string{escaped[1 : len(escaped)-1]}) {
		if strings.Contains(got, p) {
			t.Errorf("what reached the log holds a piece of a hidden secret, %d bytes long", len(p))
		}
	}
	if n := strings.Count(got, hidden); len(rec.got) != 7 || n < 8 {
		t.Errorf("got %d messages holding %s %d times, want 7 messages and it at least 8 times", len(rec.got), hidden, n)
	}
	if !strings.Contains(got, "window.Bazarr = JSON.parse(") {
		t.Errorf("what is no secret is gone too: %q", got)
	}
}
