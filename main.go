package main

import (
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"time"
)

//go:embed web/index.html
var webFS embed.FS

const Port = ":8080"

// localOnly rejects requests whose Host or Origin is not this local server,
// which blocks other websites from driving the API (CSRF / DNS rebinding).
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if host != "127.0.0.1" && host != "localhost" && host != "[::1]" && host != "::1" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Host != r.Host {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func main() {
	initStaging()
	jobManager := NewJobManager()
	mux := http.NewServeMux()

	htmlContent, err := fs.ReadFile(webFS, "web/index.html")
	if err != nil {
		log.Fatalf("cannot read embedded index.html: %v", err)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(htmlContent)
	})

	h := &Handler{jobMgr: jobManager}
	mux.HandleFunc("/api/places", h.handlePlaces)
	mux.HandleFunc("/api/browse", h.handleBrowse)
	mux.HandleFunc("/api/probe", h.handleProbe)
	mux.HandleFunc("/api/capabilities", h.handleCapabilities)
	mux.HandleFunc("/api/resolve", h.handleResolve)
	mux.HandleFunc("/api/stage", h.handleStage)
	mux.HandleFunc("/api/split", h.handleSplit)
	mux.HandleFunc("/api/merge", h.handleMerge)
	mux.HandleFunc("/api/reveal", h.handleReveal)
	mux.HandleFunc("/api/jobs/", h.handleJobRouting)

	// Prefer 8080; fall back to any free port if it is taken.
	ln, err := net.Listen("tcp", "127.0.0.1"+Port)
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			log.Fatalf("cannot listen: %v", err)
		}
	}

	addr := "http://" + ln.Addr().String()
	fmt.Printf("Server running at %s\n", addr)
	if os.Getenv("NO_BROWSER") == "" {
		go openBrowser(addr)
	}
	go GetCapabilities() // warm up NVENC detection

	server := &http.Server{Handler: localOnly(mux)}
	if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server stopped: %v", err)
	}
}

func openBrowser(u string) {
	time.Sleep(300 * time.Millisecond)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}
