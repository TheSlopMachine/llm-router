package httpapi

import (
	"net/http"
	"net/http/pprof"
	"runtime"
)

// RegisterProfiler mounts the standard net/http/pprof handlers on mux.
// Call this only on the private mux of a development build. The admin
// listener is loopback-only and is the local debug port.
func RegisterProfiler(mux *http.ServeMux) {
	// Block and mutex profiles stay empty until sampling is on.
	runtime.SetBlockProfileRate(1)
	runtime.SetMutexProfileFraction(1)

	mux.Handle("/debug/pprof/", http.HandlerFunc(pprof.Index))
	mux.Handle("/debug/pprof/cmdline", http.HandlerFunc(pprof.Cmdline))
	mux.Handle("/debug/pprof/profile", http.HandlerFunc(pprof.Profile))
	mux.Handle("/debug/pprof/symbol", http.HandlerFunc(pprof.Symbol))
	mux.Handle("/debug/pprof/trace", http.HandlerFunc(pprof.Trace))
}
