package main

import (
	"embed"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

//go:embed index.tmpl.html
var tmplFS embed.FS

var tmpl = template.Must(template.ParseFS(tmplFS, "index.tmpl.html"))

// Données passées au template (compatibles avec l'ancienne version)
type Params struct {
	PokemonID   uint64
	PokemonName string
	Name        string
	Version     string
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// ---- Relai temps réel (salons en mémoire) ----
type client struct{ ch chan []byte }

type hub struct {
	mu    sync.Mutex
	rooms map[string]map[*client]bool
}

func newHub() *hub { return &hub{rooms: map[string]map[*client]bool{}} }

func (h *hub) add(room string, c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rooms[room] == nil {
		h.rooms[room] = map[*client]bool{}
	}
	h.rooms[room][c] = true
}

func (h *hub) remove(room string, c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m := h.rooms[room]; m != nil {
		delete(m, c)
		if len(m) == 0 {
			delete(h.rooms, room)
		}
	}
}

func (h *hub) broadcast(room string, msg []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.rooms[room] {
		select {
		case c.ch <- msg:
		default:
		}
	}
}

var rooms = newHub()

func index(w http.ResponseWriter, r *http.Request) {
	p := Params{Version: env("VERSION", "dev"), Name: r.URL.Query().Get("name")}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	tmpl.ExecuteTemplate(w, "index.tmpl.html", p)
}

// SSE : flux temps réel pour un salon
func events(w http.ResponseWriter, r *http.Request) {
	room := r.URL.Query().Get("room")
	fl, ok := w.(http.Flusher)
	if room == "" || !ok {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	c := &client{ch: make(chan []byte, 32)}
	rooms.add(room, c)
	defer rooms.remove(room, c)
	fmt.Fprint(w, ": ok\n\n")
	fl.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-c.ch:
			fmt.Fprintf(w, "data: %s\n\n", msg)
			fl.Flush()
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		}
	}
}

// POST : un client envoie un message au salon
func send(w http.ResponseWriter, r *http.Request) {
	room := r.URL.Query().Get("room")
	if room == "" {
		http.Error(w, "no room", http.StatusBadRequest)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	rooms.broadcast(room, body)
	w.WriteHeader(http.StatusNoContent)
}

func main() {
	listen := fmt.Sprintf("%s:%s", env("ADDR", "0.0.0.0"), env("PORT", "8080"))
	mux := http.NewServeMux()
	// Routage par suffixe : marche quel que soit le préfixe de chemin (/romain/…)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/events"):
			events(w, r)
		case strings.HasSuffix(p, "/send"):
			send(w, r)
		default:
			index(w, r)
		}
	})
	log.Printf("starting quelpoke app on http://%s", listen)
	if err := http.ListenAndServe(listen, mux); err != nil {
		log.Fatal("failed to listen and serve:", err)
	}
}
