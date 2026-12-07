package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
)

type result struct {
	OK bool `json:"ok"`
}
type inputDTO struct {
	Token    string   `json:"token"`
	Sequence *int64   `json:"sequence"`
	X        *float64 `json:"x"`
	Z        *float64 `json:"z"`
	Attack   *bool    `json:"attack"`
}
type tokenDTO struct {
	Token string `json:"token"`
}

func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Only small, single JSON objects. No client-supplied pose, damage, actor ID or clock.
func body(w http.ResponseWriter, r *http.Request, v any) int {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return 415
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	if err != nil {
		return 413
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return 400
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(json.RawMessage)) != io.EOF {
		return 400
	}
	return 200
}
func (a *arena) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", func(w http.ResponseWriter, r *http.Request) { send(w, 200, a.info) })
	mux.HandleFunc("POST /v1/join", func(w http.ResponseWriter, r *http.Request) {
		var v struct{}
		if status := body(w, r, &v); status != 200 {
			send(w, status, result{})
			return
		}
		out, status := a.join()
		if status != 200 {
			send(w, status, result{})
			return
		}
		send(w, 200, out)
	})
	mux.HandleFunc("POST /v1/input", func(w http.ResponseWriter, r *http.Request) {
		var v inputDTO
		status := body(w, r, &v)
		if status == 200 {
			if v.Sequence == nil || v.X == nil || v.Z == nil || v.Attack == nil {
				status = 400
			} else {
				status = a.input(v.Token, *v.Sequence, *v.X, *v.Z, *v.Attack)
			}
		}
		send(w, status, result{status == 200})
	})
	mux.HandleFunc("GET /v1/frame", func(w http.ResponseWriter, r *http.Request) {
		out, status := a.frame(r.URL.Query().Get("token"))
		if status != 200 {
			send(w, status, result{})
			return
		}
		send(w, 200, out)
	})
	mux.HandleFunc("POST /v1/leave", func(w http.ResponseWriter, r *http.Request) {
		var v tokenDTO
		status := body(w, r, &v)
		if status == 200 {
			status = a.leave(v.Token)
		}
		send(w, status, result{status == 200})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// No CORS or browser-origin access; do not accept an arbitrary DNS Host resolving to localhost.
		local := false
		u := url.URL{Host: r.Host}
		addr, err := netip.ParseAddr(u.Hostname())
		if err == nil && addr.Zone() == "" && addr.IsLoopback() {
			local = true
		}
		if !local || r.Header.Get("Origin") != "" {
			send(w, 403, result{})
			return
		}
		mux.ServeHTTP(w, r)
	})
}
