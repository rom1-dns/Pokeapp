package main

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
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
		case <-stopping.Done(): // arrêt du pod : on ferme le flux, le navigateur se reconnecte sur le nouveau pod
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
// Col  : cartes obtenues dans les boosters [nombre, chromatiques, meilleure rareté]
// Recv : cartes reçues par échange · Given : cartes données (écrits uniquement par le serveur)
// Nombre réel d'une carte = Col[0] + Recv - Given
type tradeLog struct {
	Code string `json:"code"`
	K    string `json:"k"`    // done | cancel | expired
	Role string `json:"role"` // from (j'ai proposé) | to (j'ai accepté)
	With string `json:"with,omitempty"`
	Gave int    `json:"gave"`
	Got  int    `json:"got,omitempty"`
	At   int64  `json:"at"`
}

type saveData struct {
	Col        map[string][3]int `json:"col"`
	Boosters   int               `json:"boosters"`
	Badges     []int             `json:"badges"`
	Best       int               `json:"best"`
	Total      int               `json:"total"`
	Recv       map[string]int    `json:"recv"`
	Given      map[string]int    `json:"given"`
	Log        []tradeLog        `json:"log"`
	Master     int64             `json:"master"`     // date de la collection complète (carte Diplôme)
	MasterName string            `json:"masterName"` // nom inscrit sur le diplôme
}

var (
	saveMu sync.Mutex // protège les sauvegardes ET les échanges (un échange modifie deux sauvegardes)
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
	fixSave(&s)
	return &s, nil
}

func fixSave(s *saveData) {
	if s.Col == nil {
		s.Col = map[string][3]int{}
	}
	if s.Recv == nil {
		s.Recv = map[string]int{}
	}
	if s.Given == nil {
		s.Given = map[string]int{}
	}
	if s.Badges == nil {
		s.Badges = []int{}
	}
	if s.Log == nil {
		s.Log = []tradeLog{}
	}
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
	out := &saveData{}
	fixSave(out)
	seen := map[int]bool{}
	logs := map[string]bool{}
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
		for k, v := range s.Recv {
			if v > out.Recv[k] {
				out.Recv[k] = v
			}
		}
		for k, v := range s.Given {
			if v > out.Given[k] {
				out.Given[k] = v
			}
		}
		for _, l := range s.Log {
			if key := l.Code + l.K + l.Role; !logs[key] {
				logs[key] = true
				out.Log = append(out.Log, l)
			}
		}
		if s.Master > 0 && (out.Master == 0 || s.Master < out.Master) {
			out.Master = s.Master // on garde la toute première date
		}
		if s.MasterName != "" {
			out.MasterName = cleanName(s.MasterName)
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
	trimLog(out)
	return out
}

func trimLog(s *saveData) {
	sort.Slice(s.Log, func(i, j int) bool { return s.Log[i].At < s.Log[j].At })
	if len(s.Log) > 60 {
		s.Log = s.Log[len(s.Log)-60:]
	}
}

func key(id int) string { return fmt.Sprint(id) }

// nombre réel d'exemplaires d'une carte
func owned(s *saveData, id int) int {
	k := key(id)
	return s.Col[k][0] + s.Recv[k] - s.Given[k]
}

// ajoute une carte reçue (avec sa rareté) à une sauvegarde
func receive(s *saveData, id, rar int) {
	k := key(id)
	s.Recv[k]++
	e := s.Col[k]
	if rar > e[2] && rar <= 4 {
		e[2] = rar
	}
	s.Col[k] = e
}

func addLog(s *saveData, l tradeLog) {
	s.Log = append(s.Log, l)
	trimLog(s)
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
		// les échanges ne s'écrivent que côté serveur : on ignore ce que le client envoie
		in.Recv, in.Given, in.Log = nil, nil, nil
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

// ---- Échanges entre amis (un fichier JSON par échange) ----
// La carte proposée est mise de côté dès la création : impossible de la proposer deux fois.
type trade struct {
	Code     string `json:"code"`
	From     string `json:"from"`
	FromSync string `json:"fs,omitempty"` // secret : jamais renvoyé aux clients
	Offer    int    `json:"offer"`
	OfferR   int    `json:"offerR"`
	Want     []int  `json:"want"`   // vide = « l'ami choisit »
	Status   string `json:"status"` // open | done | cancel | expired
	Give     int    `json:"give,omitempty"`
	GiveR    int    `json:"giveR,omitempty"`
	To       string `json:"to,omitempty"`
	Created  int64  `json:"created"`
	Done     int64  `json:"done,omitempty"`
	Mine     bool   `json:"mine,omitempty"` // calculé : c'est mon échange
}

var (
	tradeRe  = regexp.MustCompile(`^[A-Z0-9]{6}$`)
	tradeTTL = int64(7 * 24 * 3600)
	maxOpen  = 10
)

const tradeAlpha = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func tradeDir() string             { return filepath.Join(dataDir(), "trades") }
func tradePath(code string) string { return filepath.Join(tradeDir(), code+".json") }

func writeTrade(t *trade) error {
	if err := os.MkdirAll(tradeDir(), 0o755); err != nil {
		return err
	}
	b, _ := json.Marshal(t)
	tmp := tradePath(t.Code) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, tradePath(t.Code))
}

// charge un échange ; s'il a expiré, rend la carte à son propriétaire
func loadTrade(code string) (*trade, error) {
	b, err := os.ReadFile(tradePath(code))
	if err != nil {
		return nil, err
	}
	var t trade
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, err
	}
	if t.Status == "open" && time.Now().Unix()-t.Created > tradeTTL {
		if s, err := loadSave(t.FromSync); err == nil {
			receive(s, t.Offer, t.OfferR)
			addLog(s, tradeLog{Code: t.Code, K: "expired", Role: "from", Gave: t.Offer, At: time.Now().Unix()})
			writeSave(t.FromSync, s)
		}
		t.Status, t.Done = "expired", time.Now().Unix()
		writeTrade(&t)
	}
	return &t, nil
}

func cleanName(v string) string {
	v = strings.Join(strings.Fields(v), " ")
	if r := []rune(v); len(r) > 22 {
		v = string(r[:22])
	}
	if v == "" {
		v = "Un ami"
	}
	return v
}

func newTradeCode() string {
	for {
		b := make([]byte, 6)
		for i := range b {
			b[i] = tradeAlpha[rand.Intn(len(tradeAlpha))]
		}
		c := string(b)
		if _, err := os.Stat(tradePath(c)); os.IsNotExist(err) {
			return c
		}
	}
}

func myTrades(sync string) []*trade {
	out := []*trade{}
	files, _ := os.ReadDir(tradeDir())
	for _, f := range files {
		n := f.Name()
		if !strings.HasSuffix(n, ".json") {
			continue
		}
		t, err := loadTrade(strings.TrimSuffix(n, ".json"))
		if err == nil && t.FromSync == sync && (t.Status == "open" || time.Now().Unix()-t.Done < 3*24*3600) {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created > out[j].Created })
	return out
}

func public(t *trade, sync string) trade {
	c := *t
	c.Mine = sync != "" && t.FromSync == sync
	c.FromSync = ""
	return c
}

// GET ?code=XXXXXX[&sync=] : voir un échange · GET ?action=mine&sync= : mes échanges
// POST ?action=create&sync=   {from, offer, want}
// POST ?action=accept&code=&sync= {to, give}
// POST ?action=cancel&code=&sync=
func trades(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	code := strings.ToUpper(q.Get("code"))
	sync := strings.ToUpper(q.Get("sync"))
	action := q.Get("action")
	fail := func(st int, msg string) { http.Error(w, msg, st) }
	saveMu.Lock()
	defer saveMu.Unlock()

	if sync != "" && !codeRe.MatchString(sync) {
		fail(http.StatusBadRequest, "bad sync")
		return
	}
	if r.Method == http.MethodGet {
		if action == "mine" {
			if sync == "" {
				fail(http.StatusBadRequest, "bad sync")
				return
			}
			list := []trade{}
			for _, t := range myTrades(sync) {
				list = append(list, public(t, sync))
			}
			json.NewEncoder(w).Encode(list)
			return
		}
		if !tradeRe.MatchString(code) {
			fail(http.StatusBadRequest, "bad code")
			return
		}
		t, err := loadTrade(code)
		if err != nil {
			fail(http.StatusNotFound, "not found")
			return
		}
		json.NewEncoder(w).Encode(public(t, sync))
		return
	}
	if r.Method != http.MethodPost {
		fail(http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var in struct {
		From  string `json:"from"`
		Offer int    `json:"offer"`
		Want  []int  `json:"want"`
		To    string `json:"to"`
		Give  int    `json:"give"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil && err != io.EOF {
		fail(http.StatusBadRequest, "bad json")
		return
	}
	if sync == "" {
		fail(http.StatusBadRequest, "bad sync")
		return
	}
	me, err := loadSave(sync)
	if err != nil {
		fail(http.StatusNotFound, "unknown player")
		return
	}
	reply := func(t *trade, s *saveData) {
		json.NewEncoder(w).Encode(map[string]any{"trade": public(t, sync), "save": s})
	}
	now := time.Now().Unix()

	switch action {
	case "create":
		if in.Offer < 1 || in.Offer > 5000 || len(in.Want) > 5 {
			fail(http.StatusBadRequest, "bad offer")
			return
		}
		for _, x := range in.Want {
			if x < 1 || x > 5000 {
				fail(http.StatusBadRequest, "bad want")
				return
			}
		}
		if owned(me, in.Offer) < 1 {
			fail(http.StatusConflict, "not owned")
			return
		}
		open := 0
		for _, t := range myTrades(sync) {
			if t.Status == "open" {
				open++
			}
		}
		if open >= maxOpen {
			fail(http.StatusTooManyRequests, "too many open trades")
			return
		}
		t := &trade{Code: newTradeCode(), From: cleanName(in.From), FromSync: sync, Offer: in.Offer,
			OfferR: me.Col[key(in.Offer)][2], Want: in.Want, Status: "open", Created: now}
		if t.Want == nil {
			t.Want = []int{}
		}
		me.Given[key(in.Offer)]++ // mise de côté
		if err := writeTrade(t); err != nil {
			log.Println("trade:", err)
			fail(http.StatusInternalServerError, "storage error")
			return
		}
		writeSave(sync, me)
		reply(t, me)

	case "accept", "cancel":
		if !tradeRe.MatchString(code) {
			fail(http.StatusBadRequest, "bad code")
			return
		}
		t, err := loadTrade(code)
		if err != nil {
			fail(http.StatusNotFound, "not found")
			return
		}
		if t.Status != "open" {
			w.WriteHeader(http.StatusConflict)
			reply(t, me)
			return
		}
		if action == "cancel" {
			if t.FromSync != sync {
				fail(http.StatusForbidden, "not yours")
				return
			}
			receive(me, t.Offer, t.OfferR) // la carte revient
			addLog(me, tradeLog{Code: t.Code, K: "cancel", Role: "from", Gave: t.Offer, At: now})
			t.Status, t.Done = "cancel", now
			writeTrade(t)
			writeSave(sync, me)
			reply(t, me)
			return
		}
		if t.FromSync == sync {
			fail(http.StatusBadRequest, "own trade")
			return
		}
		if in.Give < 1 || in.Give > 5000 || owned(me, in.Give) < 1 {
			fail(http.StatusConflict, "not owned")
			return
		}
		if len(t.Want) > 0 {
			ok := false
			for _, x := range t.Want {
				ok = ok || x == in.Give
			}
			if !ok {
				fail(http.StatusConflict, "not wanted")
				return
			}
		}
		other, err := loadSave(t.FromSync)
		if err != nil {
			fail(http.StatusGone, "owner gone")
			return
		}
		t.Give, t.GiveR, t.To = in.Give, me.Col[key(in.Give)][2], cleanName(in.To)
		me.Given[key(in.Give)]++
		receive(me, t.Offer, t.OfferR)
		receive(other, t.Give, t.GiveR)
		addLog(me, tradeLog{Code: t.Code, K: "done", Role: "to", With: t.From, Gave: t.Give, Got: t.Offer, At: now})
		addLog(other, tradeLog{Code: t.Code, K: "done", Role: "from", With: t.To, Gave: t.Offer, Got: t.Give, At: now})
		t.Status, t.Done = "done", now
		if err := writeTrade(t); err != nil {
			log.Println("trade:", err)
			fail(http.StatusInternalServerError, "storage error")
			return
		}
		writeSave(t.FromSync, other)
		writeSave(sync, me)
		reply(t, me)

	default:
		fail(http.StatusBadRequest, "bad action")
	}
}

// ---- Exploitation : santé, version, logs, arrêt propre ----

var (
	ready                    atomic.Bool // false pendant le démarrage et l'arrêt : le pod ne reçoit plus de trafic
	stopping, stopEverything = context.WithCancel(context.Background())
)

// /healthz (liveness) : le processus répond. Volontairement simple : on ne redémarre pas un pod pour un disque plein.
func healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintln(w, "ok")
}

// /readyz (readiness) : prêt à servir = pas en train de s'arrêter ET le disque des sauvegardes est utilisable.
func readyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !ready.Load() {
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	if err := os.MkdirAll(dataDir(), 0o755); err != nil {
		http.Error(w, "data dir: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	f, err := os.CreateTemp(dataDir(), ".ready-*")
	if err != nil {
		http.Error(w, "data dir not writable", http.StatusServiceUnavailable)
		return
	}
	f.Close()
	os.Remove(f.Name())
	fmt.Fprintln(w, "ready")
}

// /version : la version déployée (pour le smoke test et Uptime Kuma)
func version(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]string{"version": env("VERSION", "dev")})
}

// Journal d'accès minimal et conforme RGPD : IP tronquée, pas de query string
// (elle contient les codes de synchro, qui sont des secrets), pas les sondes Kubernetes.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *recorder) WriteHeader(c int) { r.status = c; r.ResponseWriter.WriteHeader(c) }
func (r *recorder) Write(b []byte) (int, error) {
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}
func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func anonIP(r *http.Request) string {
	ip := r.Header.Get("X-Forwarded-For")
	if i := strings.IndexByte(ip, ','); i >= 0 {
		ip = ip[:i]
	}
	ip = strings.TrimSpace(ip)
	if ip == "" {
		ip, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	p := net.ParseIP(ip)
	switch {
	case p == nil:
		return "-"
	case p.To4() != nil:
		return p.Mask(net.CIDRMask(24, 32)).String() // 81.12.34.0
	default:
		return p.Mask(net.CIDRMask(48, 128)).String()
	}
}

func accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasSuffix(p, "/healthz") || strings.HasSuffix(p, "/readyz") {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		ua := r.UserAgent()
		if len(ua) > 60 {
			ua = ua[:60]
		}
		log.Printf("%s %s %s %d %dB %s %q", anonIP(r), r.Method, p, rec.status, rec.bytes, time.Since(start).Round(time.Millisecond), ua)
	})
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	listen := fmt.Sprintf("%s:%s", env("ADDR", "0.0.0.0"), env("PORT", "8080"))
	mux := http.NewServeMux()
	// Routage par suffixe : marche quel que soit le préfixe de chemin (/romain/…)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/healthz"):
			healthz(w, r)
		case strings.HasSuffix(p, "/readyz"):
			readyz(w, r)
		case strings.HasSuffix(p, "/version"):
			version(w, r)
		case strings.HasSuffix(p, "/events"):
			events(w, r)
		case strings.HasSuffix(p, "/send"):
			send(w, r)
		case strings.HasSuffix(p, "/save"):
			save(w, r)
		case strings.HasSuffix(p, "/trade"):
			trades(w, r)
		default:
			index(w, r)
		}
	})
	srv := &http.Server{
		Addr:              listen,
		Handler:           accessLog(mux),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	// Arrêt propre : Kubernetes envoie SIGTERM. On passe "pas prêt", on attend que la Gateway
	// retire le pod (DRAIN_SECONDS), on ferme les flux SSE, puis on termine les requêtes en cours.
	sig, stopSig := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stopSig()
	go func() {
		<-sig.Done()
		ready.Store(false)
		drain := 0
		fmt.Sscan(env("DRAIN_SECONDS", "0"), &drain)
		log.Printf("SIGTERM reçu : plus de nouveau trafic, attente de %ds avant l'arrêt", drain)
		time.Sleep(time.Duration(drain) * time.Second)
		stopEverything()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Println("arrêt forcé :", err)
		}
	}()

	ready.Store(true)
	log.Printf("starting quelpoke %s on http://%s", env("VERSION", "dev"), listen)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal("failed to listen and serve:", err)
	}
	log.Println("arrêt terminé proprement")
}
