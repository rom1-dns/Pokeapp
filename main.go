package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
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

// ---- Sauvegarde des collections (un fichier JSON par code de synchro) ----
type saveData struct {
	Col      map[string][3]int `json:"col"`
	Boosters int               `json:"boosters"`
	Badges   []int             `json:"badges"`
	Best     int               `json:"best"`
	Total    int               `json:"total"`
}

var (
	saveMu sync.Mutex
	codeRe = regexp.MustCompile(`^[A-Z0-9]{8}$`)
)

func dataDir() string { return env("DATA_DIR", "./data") }

func loadSave(code string) (*saveData, error) {
	b, err := os.ReadFile(filepath.Join(dataDir(), code+".json"))
	if err != nil {
		return nil, err
	}
	var s saveData
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func writeSave(code string, s *saveData) error {
	if err := os.MkdirAll(dataDir(), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dataDir(), code+".json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dataDir(), code+".json"))
}

// Fusion : une collection ne fait que grandir, on garde le maximum de chaque valeur.
func mergeSave(list ...*saveData) *saveData {
	out := &saveData{Col: map[string][3]int{}, Badges: []int{}}
	seen := map[int]bool{}
	for _, s := range list {
		if s == nil {
			continue
		}
		for k, v := range s.Col {
			o := out.Col[k]
			for i := 0; i < 3; i++ {
				if v[i] > o[i] {
					o[i] = v[i]
				}
			}
			out.Col[k] = o
		}
		if s.Boosters > out.Boosters {
			out.Boosters = s.Boosters
		}
		if s.Best > out.Best {
			out.Best = s.Best
		}
		if s.Total > out.Total {
			out.Total = s.Total
		}
		for _, x := range s.Badges {
			if !seen[x] {
				seen[x] = true
				out.Badges = append(out.Badges, x)
			}
		}
	}
	sort.Ints(out.Badges)
	return out
}

// GET : lire une sauvegarde · POST : fusionner et renvoyer le résultat
func save(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(r.URL.Query().Get("code"))
	if !codeRe.MatchString(code) {
		http.Error(w, "bad code", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	saveMu.Lock()
	defer saveMu.Unlock()
	cur, err := loadSave(code)
	switch r.Method {
	case http.MethodGet:
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(cur)
	case http.MethodPost:
		var in saveData
		if err := json.NewDecoder(io.LimitReader(r.Body, 512<<10)).Decode(&in); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if len(in.Col) > 5000 {
			http.Error(w, "too big", http.StatusRequestEntityTooLarge)
			return
		}
		m := mergeSave(cur, &in)
		if err := writeSave(code, m); err != nil {
			log.Println("save:", err)
			http.Error(w, "storage error", http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(m)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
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
		case strings.HasSuffix(p, "/save"):
			save(w, r)
		default:
			index(w, r)
		}
	})
	log.Printf("starting quelpoke app on http://%s", listen)
	if err := http.ListenAndServe(listen, mux); err != nil {
		log.Fatal("failed to listen and serve:", err)
	}
}
