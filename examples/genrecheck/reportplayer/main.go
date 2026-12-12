// Command reportplayer serves completed, already-public local replay files.
// It is an inspection client, not an authenticated game/spectator gateway.
package main

import (
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"time"

	br "github.com/tjbdwanghaibo/roost-core/gameplay/battlereport"
)

//go:embed index.html player.mjs app.mjs
var web embed.FS

func routes(sources map[string]*br.Source) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServer(http.FS(web)))
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /api/list", func(w http.ResponseWriter, r *http.Request) {
		ids := make([]string, 0, len(sources))
		for id := range sources {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		write(w, ids)
	})
	mux.HandleFunc("GET /api/report", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		s := sources[q.Get("id")]
		if s == nil {
			http.NotFound(w, r)
			return
		}
		n, e := strconv.Atoi(q.Get("cursor"))
		if e != nil {
			http.Error(w, "invalid cursor", 400)
			return
		}
		var data any
		switch q.Get("op") {
		case "checkpoint":
			data, e = s.Snapshot(n, s.Len())
		case "page":
			data, e = s.Page(n, 8, s.Len())
		default:
			e = br.ErrCursor
		}
		if e != nil {
			http.Error(w, "invalid cursor or operation", 400)
			return
		}
		write(w, data)
	})
	return mux
}
func load(path string) (string, *br.Source, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return "", nil, e
	}
	if !st.Mode().IsRegular() || st.Size() > 32<<20 {
		return "", nil, errors.New("expected a regular report of at most 32 MiB")
	}
	var r br.Report
	d := json.NewDecoder(io.LimitReader(f, 32<<20))
	d.DisallowUnknownFields()
	if e = d.Decode(&r); e != nil {
		return "", nil, e
	}
	if e = d.Decode(&struct{}{}); e != io.EOF {
		return "", nil, errors.New("unexpected trailing data")
	}
	s, e := br.New(r)
	return r.ID, s, e
}
func main() {
	port := flag.Uint("port", 8784, "local HTTP port (0: automatic)")
	flag.Parse()
	if flag.NArg() == 0 {
		log.Fatal("usage: reportplayer [-port number] public-report.json [another.json ...]")
	}
	sources := map[string]*br.Source{}
	for _, p := range flag.Args() {
		id, s, e := load(p)
		if e != nil {
			log.Fatalf("%s: %v", p, e)
		}
		if sources[id] != nil {
			log.Fatalf("duplicate report ID: %s", id)
		}
		sources[id] = s
	}
	l, e := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", *port))
	if e != nil {
		log.Fatal(e)
	}
	log.Printf("public completed replays: http://%s/", l.Addr())
	server := &http.Server{Handler: routes(sources), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
	log.Fatal(server.Serve(l))
}
