// SPDX-License-Identifier: GPL-3.0-only
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/divbast/ci/harness"
)

// testImages names, by stage, each image the suite runs beside Bazarr's,
// pinned by tag and digest, where Renovate's dockerfile manager moves it.
const testImages = "testdata/images.Dockerfile"

// fromLine is one FROM of testImages: the image, then its stage's name.
var fromLine = regexp.MustCompile(`(?m)^FROM (\S+:\S+@sha256:[0-9a-f]{64}) AS (\S+)$`)

// testImage is the image testImages names for stage.
func testImage(tb testing.TB, stage string) string {
	tb.Helper()
	data, err := os.ReadFile(testImages)
	if err != nil {
		tb.Fatal(err)
	}
	for _, m := range fromLine.FindAllStringSubmatch(string(data), -1) {
		if m[2] == stage {
			return m[1]
		}
	}
	tb.Fatalf("%s has no FROM <name>:<tag>@sha256:<digest> AS %s", testImages, stage)
	return ""
}

// postgresReadyWithin bounds PostgreSQL's first start: initdb, then the
// server.
const postgresReadyWithin = 2 * time.Minute

// postgresCode is Python that connects, through Bazarr's psycopg2, to the
// database Bazarr's POSTGRES_* variables name, as Bazarr does, and
// prints, as JSON, the tables in its public schema, the revision
// alembic_version records, and the head of Bazarr's migrations: the one
// revision in /app/migrations/versions no other names as its
// down_revision.
const postgresCode = `import glob, json, os, re, runpy
runpy.run_path("/app/bazarr/app/libs.py")
import psycopg2
db = psycopg2.connect(host=os.environ["POSTGRES_HOST"], port=os.environ["POSTGRES_PORT"],
    dbname=os.environ["POSTGRES_DATABASE"], user=os.environ["POSTGRES_USERNAME"], password=os.environ["POSTGRES_PASSWORD"])
cur = db.cursor()
cur.execute("SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' ORDER BY table_name")
tables = [r[0] for r in cur.fetchall()]
cur.execute("SELECT version_num FROM alembic_version")
applied = [r[0] for r in cur.fetchall()]
revs, downs = set(), set()
for f in glob.glob("/app/migrations/versions/*.py"):
    text = open(f).read()
    revs.update(re.findall(r"^revision = ['\"](\w+)['\"]", text, re.M))
    downs.update(re.findall(r"^down_revision = ['\"](\w+)['\"]", text, re.M))
print(json.dumps({"tables": tables, "applied": applied, "heads": sorted(revs - downs),
                  "sqlite": os.path.exists("/config/db/bazarr.db")}))
`

// bazarrTables are tables Bazarr's models define, which create_all and
// the migrations make: a sample of its media, subtitles, history and
// settings tables.
var bazarrTables = []string{
	"system", "table_episodes", "table_episodes_subtitles", "table_history", "table_history_movie",
	"table_languages_profiles", "table_movies", "table_movies_subtitles", "table_settings_languages", "table_shows",
}

// TestPostgres runs Bazarr on PostgreSQL, testImages' postgres, with
// POSTGRES_ENABLED=true and the POSTGRES_* variables Bazarr's
// app/database.py reads: Bazarr starts healthy, the migrations apply, as
// alembic_version records the head of Bazarr's own, Bazarr's tables
// exist, and Bazarr made no SQLite database.
func TestPostgres(t *testing.T) {
	t.Parallel()
	e, image := underTest(t)
	tb := redacting(t)
	ctx := tb.Context()
	network, err := e.Network(ctx, tb, "", "", true)
	if err != nil {
		tb.Fatal(err)
	}
	password := randomHex(tb, 16)
	tb.hide(password)
	pg, err := e.Start(ctx, tb, &harness.RunSpec{
		Image: testImage(tb, "postgres"), Network: network, Confine: harness.Unconfined(),
		Env:   map[string]string{"POSTGRES_USER": "bazarr", "POSTGRES_PASSWORD": password, "POSTGRES_DB": "bazarr"},
		Extra: engineLogs(e),
	})
	if err != nil {
		tb.Fatal(err)
	}
	// pg_isready over TCP: the server initdb starts first listens on its
	// socket alone, so only the server that stays answers on 5432
	err = harness.Poll(ctx, postgresReadyWithin, healthEvery, func(ctx context.Context) error {
		res, perr := pg.Exec(ctx, nil, "pg_isready", "-h", "127.0.0.1", "-p", "5432", "-U", "bazarr")
		switch {
		case perr != nil:
			return harness.NotYet(perr)
		case res.Code != 0:
			return harness.NotYet(fmt.Errorf("pg_isready exits %d: %s", res.Code, res.Stdout))
		}
		return nil
	})
	if err != nil {
		tb.Fatalf("PostgreSQL never became ready: %v", err)
	}
	in, err := pg.Inspect(ctx)
	if err != nil || in.IP == "" {
		tb.Fatalf("%s reports no address for %s: %v", e.Name(), pg, err)
	}
	spec := bazarrSpec(e, image, harness.Contract(tmpfsSize), configVolume(tb, e))
	spec.Network = network
	spec.Env = map[string]string{
		"POSTGRES_ENABLED": "true", "POSTGRES_HOST": in.IP, "POSTGRES_PORT": "5432",
		"POSTGRES_DATABASE": "bazarr", "POSTGRES_USERNAME": "bazarr", "POSTGRES_PASSWORD": password,
	}
	c, err := e.Start(ctx, tb, &spec)
	if err != nil {
		tb.Fatal(err)
	}
	if err = waitHealthy(ctx, c); err != nil {
		tb.Fatalf("Bazarr never became healthy on PostgreSQL: %v", err)
	}
	key, err := apiKey(ctx, c)
	if err != nil {
		tb.Fatal(err)
	}
	hideKey(tb, key)
	var got struct {
		Tables  []string
		Applied []string
		Heads   []string
		SQLite  bool
	}
	out, err := inPython(ctx, c, "", postgresCode)
	if err != nil {
		tb.Fatal(err)
	}
	if err = json.Unmarshal([]byte(out), &got); err != nil {
		tb.Fatal(errors.Join(err, errors.New(harness.Clip(out))))
	}
	checks := harness.NewChecks(tb)
	checks.True("Bazarr's migrations have one head", len(got.Heads) == 1, strings.Join(got.Heads, ", "))
	harness.Equal(checks, "alembic_version records the head of Bazarr's migrations", strings.Join(got.Heads, ", "), strings.Join(got.Applied, ", "))
	for _, table := range bazarrTables {
		checks.True("the table "+table+" exists", slices.Contains(got.Tables, table), strings.Join(got.Tables, ", "))
	}
	checks.True("Bazarr made no SQLite database", !got.SQLite, "")
}
