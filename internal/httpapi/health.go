// Package httpapi menyediakan transport HTTP untuk Maybooth.
package httpapi

import (
	"io"
	"net"
	"net/http"
	"os"
)

const (
	defaultHost = "127.0.0.1"
	defaultPort = "8080"
)

// ListenAddr mengembalikan alamat loopback untuk proses lokal.
//
// HOST dan PORT dapat diubah lewat environment. Default sengaja loopback agar
// proses pengembangan tidak terbuka ke jaringan secara tidak sengaja. Deployment
// menetapkan HOST sendiri sesuai rencana infrastruktur.
func ListenAddr() string {
	host := os.Getenv("HOST")
	if host == "" {
		host = defaultHost
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = defaultPort
	}
	return net.JoinHostPort(host, port)
}

// NewHandler mengembalikan router HTTP Sprint 0.
func NewHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealthz)
	return mux
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `{"status":"ok"}`)
}
