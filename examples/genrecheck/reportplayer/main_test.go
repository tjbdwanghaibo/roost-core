package main

import (
	"encoding/json"
	br "github.com/tjbdwanghaibo/roost-core/gameplay/battlereport"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Replay the checked-in real exports; the combined runner supplies freshly produced files instead.
func TestProducerExportsThroughRealPlayer(t *testing.T) {
	dir := os.Getenv("ROOST_REPORT_OUT")
	if dir == "" {
		dir = "testdata"
	}
	sources := map[string]*br.Source{}
	paths := []string{}
	for _, n := range []string{"auto-chess.json", "card-rpg.json"} {
		path := filepath.Join(dir, n)
		id, s, e := load(path)
		if e != nil {
			t.Fatal(e)
		}
		sources[id] = s
		paths = append(paths, path)
	}
	if len(sources) != 2 {
		t.Fatal("report IDs must be distinct")
	}
	srv := httptest.NewServer(routes(sources))
	defer srv.Close()
	ctx := t.Context()
	args := append([]string{"verify-reports.mjs", srv.URL}, paths...)
	out, e := exec.CommandContext(ctx, "node", args...).CombinedOutput()
	t.Logf("player integration: %s", out)
	if e != nil {
		t.Fatal(e)
	}
}

func TestReportRoundsTripPublicPages(t *testing.T) {
	r := br.Report{ID: "duel", Initial: []br.Unit{{ID: 1, MaxHP: 10, HP: 10}}, Result: "won"}
	for i := 1; i <= 10; i++ {
		r.Events = append(r.Events, br.Event{Step: i, Kind: "damage", Updates: []br.Unit{{ID: 1, MaxHP: 10, HP: int64(10 - i)}}})
	}
	s, e := br.New(r)
	if e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(routes(map[string]*br.Source{r.ID: s}))
	defer srv.Close()
	get := func(path string, v any) {
		t.Helper()
		resp, e := srv.Client().Get(srv.URL + path)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatal(resp.Status)
		}
		if e = json.NewDecoder(resp.Body).Decode(v); e != nil {
			t.Fatal(e)
		}
	}
	var p br.Page
	get("/api/report?id=duel&op=page&cursor=0", &p)
	if len(p.Events) != 8 || p.Result != "" {
		t.Fatal(p)
	}
	var cp br.Checkpoint
	get("/api/report?id=duel&op=checkpoint&cursor=4", &cp)
	if cp.BaseSeq != 0 || cp.Result != "" || cp.Revision != p.Revision {
		t.Fatal(cp)
	}
	get("/api/report?id=duel&op=page&cursor=8", &p)
	if p.Result != "won" || len(p.Events) != 2 || p.Events[1].Updates[0].HP != 0 {
		t.Fatal(p)
	}
	for _, path := range []string{"/api/report?id=private&op=page&cursor=0", "/api/report?id=duel&op=checkpoint&cursor=11"} {
		resp, e := http.Get(srv.URL + path)
		if e != nil {
			t.Fatal(e)
		}
		resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Fatal(path, resp.Status)
		}
	}
}
