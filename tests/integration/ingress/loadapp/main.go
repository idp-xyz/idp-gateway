// Command loadapp is the application stand-in for the ingress load test (tests/integration/ingress/load.py). Test-only: it is not part of any
// shipped bundle. It is as fast and as dull as a stand-in can be, so that the application is never what the test measures: no token check, no
// fsync per request, no per-request log line. It counts instead.
//
//	GET/POST/... <any path>[?resp=<bytes>][&delay=<ms>]   200 JSON, body padded to resp bytes; waits delay ms first
//	GET /__stats                                          counters (JSON)
//	POST /__reset                                         counters back to zero
//
// -idle-timeout <duration> closes a connection that has been idle that long (like gunicorn's 2 s keep-alive); 0 keeps it open. "accepted_connections"
// in the stats is the number of connections the application accepted since the last reset: with keep-alive in the bridge it stays far below the
// number of requests.
//
// What it counts (all since the last reset): requests by status, by method, bytes of request bodies received, the highest number of requests in
// flight at once, and the requests per verified subject (the x-idp-verified-subject header the gateway adds), up to 2000 distinct subjects.
package main

import (
	"encoding/json"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

var (
	total, bytesIn, inflight, maxInflight, delayed, accepted atomic.Int64
	byStatus                                                 [600]atomic.Int64
	mu                                                       sync.Mutex
	byMethod                                                 = map[string]int64{}
	bySubject                                                = map[string]int64{}
	subjectsOverflow                                         int64
	pad                                                      = make([]byte, 4<<20)
)

func init() {
	for i := range pad {
		pad[i] = 'x'
	}
}

func handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/__stats":
		stats(w)
		return
	case "/__reset":
		reset()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	n := inflight.Add(1)
	defer inflight.Add(-1)
	for {
		m := maxInflight.Load()
		if n <= m || maxInflight.CompareAndSwap(m, n) {
			break
		}
	}
	read, _ := io.Copy(io.Discard, r.Body)
	bytesIn.Add(read)
	q := r.URL.Query()
	if d, err := strconv.Atoi(q.Get("delay")); err == nil && d > 0 {
		delayed.Add(1)
		time.Sleep(time.Duration(d) * time.Millisecond)
	}
	size := 64
	if s, err := strconv.Atoi(q.Get("resp")); err == nil && s >= 0 && s <= len(pad) {
		size = s
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(size))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		if size >= 2 {
			_, _ = w.Write([]byte(`{"`))
			_, _ = w.Write(pad[:size-2])
		} else {
			_, _ = w.Write(pad[:size])
		}
	}
	total.Add(1)
	byStatus[200].Add(1)
	sub := r.Header.Get("X-Idp-Verified-Subject")
	mu.Lock()
	byMethod[r.Method]++
	if sub != "" {
		if _, ok := bySubject[sub]; ok || len(bySubject) < 2000 {
			bySubject[sub]++
		} else {
			subjectsOverflow++
		}
	}
	mu.Unlock()
}

func stats(w http.ResponseWriter) {
	st := map[string]int64{}
	for i := range byStatus {
		if v := byStatus[i].Load(); v != 0 {
			st[strconv.Itoa(i)] = v
		}
	}
	mu.Lock()
	out := map[string]any{"requests": total.Load(), "by_status": st, "by_method": byMethod, "request_body_bytes": bytesIn.Load(),
		"accepted_connections": accepted.Load(), "max_in_flight": maxInflight.Load(), "in_flight_now": inflight.Load(), "delayed_requests": delayed.Load(),
		"subjects": len(bySubject), "subjects_overflow_requests": subjectsOverflow, "by_subject": bySubject}
	body, _ := json.Marshal(out)
	mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func reset() {
	total.Store(0)
	bytesIn.Store(0)
	maxInflight.Store(inflight.Load())
	delayed.Store(0)
	accepted.Store(0)
	for i := range byStatus {
		byStatus[i].Store(0)
	}
	mu.Lock()
	byMethod, bySubject, subjectsOverflow = map[string]int64{}, map[string]int64{}, 0
	mu.Unlock()
}

func main() {
	addr := flag.String("listen", "0.0.0.0:8000", "listen address")
	idle := flag.Duration("idle-timeout", 0, "close a connection idle for this long (0: never)")
	flag.Parse()
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(handle), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: *idle,
		ConnState: func(_ net.Conn, st http.ConnState) {
			if st == http.StateNew {
				accepted.Add(1)
			}
		}}
	log.Fatal(srv.Serve(ln))
}
