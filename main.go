package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

// version is set at release time with -ldflags "-X main.version=v1.2.3".
var version = "dev"

type Server struct {
	cfg   *Config
	cloud *Cloud
	local *LocalClient

	history    *History
	watchEvery time.Duration
}

func main() {
	defPath, err := defaultConfigPath()
	if err != nil {
		log.Fatalf("ホームディレクトリを特定できません: %v", err)
	}
	configPath := flag.String("config", defPath, "設定ファイルのパス")
	port := flag.Int("port", 0, "待ち受けポート（設定ファイルより優先）")
	bind := flag.String("bind", "", "待ち受けアドレス（設定ファイルより優先）")
	logPath := flag.String("log", "", "ログの出力先ファイル（省略時は標準エラー出力）")
	watchEvery := flag.Duration("watch", 30*time.Second, "パネル以外からの操作を確認する間隔（0 で確認しない）")
	install := flag.Bool("install", false, "このPCにインストールして自動起動を登録する（Windows）")
	uninstall := flag.Bool("uninstall", false, "アンインストールする（Windows）")
	quiet := flag.Bool("quiet", false, "-install / -uninstall でダイアログを出さない")
	showVersion := flag.Bool("version", false, "バージョンを表示して終了")
	flag.Parse()

	if *showVersion {
		fmt.Println("remo-panel", version)
		return
	}
	// The Windows release is a single .exe that installs itself when
	// double-clicked; see installer_windows.go.
	switch {
	case *uninstall:
		os.Exit(runUninstall(*quiet))
	case *install || launchedAsInstaller():
		os.Exit(runInstall(*quiet))
	}

	// launchd and systemd pass arguments verbatim, so "~/Library/Logs/..."
	// in the macOS LaunchAgent has to be expanded here.
	*logPath = expandHome(*logPath)
	*configPath = expandHome(*configPath)

	// The Windows autostart build runs without a console, so it needs
	// somewhere to put its output.
	if *logPath != "" {
		if err := os.MkdirAll(filepath.Dir(*logPath), 0o700); err == nil {
			if f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				defer f.Close()
				log.SetOutput(f)
			}
		}
	}

	cfg, err := LoadConfig(*configPath)
	if err != nil {
		log.Fatalf("設定の読み込みに失敗しました: %v", err)
	}
	// Flags win over the file, but are not written back to it.
	if *port != 0 || *bind != "" {
		_ = cfg.Update(func(s *Settings) {
			if *port != 0 {
				s.Port = *port
			}
			if *bind != "" {
				s.Bind = *bind
			}
		})
	}
	snap := cfg.Snapshot()

	// Below 15 seconds the checks alone would use up most of the rate limit.
	if *watchEvery > 0 && *watchEvery < 15*time.Second {
		*watchEvery = 15 * time.Second
	}
	s := &Server{
		cfg: cfg, cloud: NewCloud(cfg), local: NewLocalClient(cfg),
		history: OpenHistory(filepath.Dir(cfg.Path())), watchEvery: *watchEvery,
	}
	s.cloud.onList = s.history.Observe

	addr := net.JoinHostPort(snap.Bind, strconv.Itoa(snap.Port))
	srv := &http.Server{
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("%s を開けません: %v\n別のインスタンスが起動していませんか？ `-port 8081` で変更できます。", addr, err)
	}

	log.Printf("remo-panel: http://localhost:%d/ で待ち受け中", snap.Port)
	log.Printf("設定ファイル: %s", cfg.Path())
	if snap.Bind != "127.0.0.1" && snap.Bind != "localhost" {
		if snap.AccessKey == "" {
			log.Printf("警告: %s で待ち受けています。同一LANの誰でも家電を操作できます。設定画面でアクセスキーを設定してください。", snap.Bind)
		}
		for _, ip := range localIPv4s() {
			log.Printf("LAN から: http://%s:%d/", ip, snap.Port)
		}
	}
	if snap.Token == "" {
		log.Printf("アクセストークン未設定。ブラウザで開いて設定画面から登録してください。")
	}

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("サーバが停止しました: %v", err)
		}
	}()

	if *watchEvery > 0 {
		go s.watch(context.Background(), *watchEvery)
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	log.Println("終了します")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func expandHome(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, strings.TrimPrefix(p[1:], "/"))
}

func localIPv4s() []string {
	var out []string
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		if ipnet, ok := a.(*net.IPNet); ok && !ipnet.IP.IsLoopback() {
			if v4 := ipnet.IP.To4(); v4 != nil {
				out = append(out, v4.String())
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Routing
// ---------------------------------------------------------------------------

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatal(err)
	}
	mux.Handle("GET /", http.FileServer(http.FS(sub)))

	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("GET /api/history", s.handleHistory)
	mux.HandleFunc("POST /api/settings", s.handleSaveSettings)

	mux.HandleFunc("POST /api/signals/{id}/send", s.handleSendSignal)
	mux.HandleFunc("POST /api/appliances/{id}/light", s.handleLight)
	mux.HandleFunc("POST /api/appliances/{id}/tv", s.handleTV)
	mux.HandleFunc("POST /api/appliances/{id}/aircon", s.handleAircon)
	mux.HandleFunc("POST /api/appliances/{id}/power", s.handleSetPower)

	mux.HandleFunc("POST /api/local/capture", s.handleLocalCapture)
	mux.HandleFunc("POST /api/local/signals", s.handleLocalSave)
	mux.HandleFunc("POST /api/local/signals/{id}/send", s.handleLocalSend)
	mux.HandleFunc("POST /api/local/signals/{id}/delete", s.handleLocalDelete)
	mux.HandleFunc("POST /api/local/test", s.handleLocalTest)

	return s.withAuth(s.withLogging(mux))
}

// withAuth is a no-op while bound to loopback. Once the panel is exposed to
// the LAN, an access key is the only thing standing between a guest on the
// Wi-Fi and the air conditioner.
func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := s.cfg.Snapshot().AccessKey
		if key == "" {
			next.ServeHTTP(w, r)
			return
		}
		given := r.Header.Get("X-Access-Key")
		if given == "" {
			given = r.URL.Query().Get("k")
		}
		if given == "" {
			if c, err := r.Cookie("remo_key"); err == nil {
				given = c.Value
			}
		}
		if subtle.ConstantTimeCompare([]byte(given), []byte(key)) != 1 {
			http.Error(w, "アクセスキーが必要です (?k=... を付けてアクセスしてください)", http.StatusUnauthorized)
			return
		}
		// Remember it so in-page fetches and reloads do not need ?k= again.
		http.SetCookie(w, &http.Cookie{
			Name: "remo_key", Value: key, Path: "/",
			HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 86400 * 365,
		})
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			start := time.Now()
			next.ServeHTTP(w, r)
			log.Printf("%s %s (%s)", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr maps upstream failures onto meaningful status codes so the UI can
// say "レート制限" rather than a generic error.
func writeErr(w http.ResponseWriter, err error) {
	var apiErr *APIError
	status := http.StatusBadGateway
	msg := err.Error()

	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			status = http.StatusUnauthorized
			msg = "アクセストークンが無効か、権限が足りません。設定画面で再登録してください。"
		case http.StatusTooManyRequests:
			status = http.StatusTooManyRequests
			msg = "Nature API のレート制限に達しました（5分あたり30リクエスト）。しばらく待ってから再試行してください。"
		case http.StatusNoContent:
			status = http.StatusConflict
			msg = apiErr.Body
		default:
			status = apiErr.Status
			if status < 400 {
				status = http.StatusBadGateway
			}
		}
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	return dec.Decode(v)
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

// How old a cached appliance list may be before /api/state refetches it.
//
// Opening the page or pressing 更新 wants reasonably current data. The tab's
// periodic refresh (every 2 minutes) does not: with the 60 second limit every
// one of its polls found the cache expired, so an idle tab alone spent 2-3 of
// the 30 requests allowed per 5 minutes. Sensor readings and state changed
// from elsewhere still show up within a few minutes; changes made from this
// panel update the cache or the page directly.
const (
	listMaxAge       = 60 * time.Second
	backgroundMaxAge = 5 * time.Minute
)

type stateResponse struct {
	Configured    bool          `json:"configured"`
	RemoLocalHost string        `json:"remoLocalHost"`
	Bind          string        `json:"bind"`
	HasAccessKey  bool          `json:"hasAccessKey"`
	Appliances    []Appliance   `json:"appliances"`
	LocalSignals  []LocalSignal `json:"localSignals"`
	RateLimit     RateLimit     `json:"rateLimit"`
	// PowerGuess is the panel's own on/off guess for TVs and learned
	// remotes, which the API reports nothing about (see power.go).
	PowerGuess map[string]string `json:"powerGuess"`
	// Stale means the list could not be refreshed and is a fallback copy.
	Stale bool   `json:"stale"`
	Error string `json:"error,omitempty"`
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	snap := s.cfg.Snapshot()
	resp := stateResponse{
		Configured:    snap.Token != "",
		RemoLocalHost: snap.RemoLocalHost,
		Bind:          snap.Bind,
		HasAccessKey:  snap.AccessKey != "",
		LocalSignals:  snap.LocalSignals,
		PowerGuess:    snap.PowerGuess,
	}
	if resp.LocalSignals == nil {
		resp.LocalSignals = []LocalSignal{}
	}

	if snap.Token != "" {
		maxAge := listMaxAge
		switch {
		case r.URL.Query().Get("refresh") == "1":
			maxAge = 0
		case r.URL.Query().Get("bg") == "1":
			maxAge = backgroundMaxAge
		}
		list, stale, err := s.cloud.Appliances(r.Context(), maxAge)
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusTooManyRequests {
				resp.Error = "レート制限中です。しばらく待ってから再読み込みしてください。"
			} else {
				resp.Error = err.Error()
			}
		}
		resp.Appliances = list
		resp.Stale = stale
	}
	if resp.Appliances == nil {
		resp.Appliances = []Appliance{}
	}
	resp.RateLimit = s.cloud.RateLimit()
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Token         *string `json:"token"`
		RemoLocalHost *string `json:"remoLocalHost"`
		Bind          *string `json:"bind"`
		AccessKey     *string `json:"accessKey"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "リクエストが不正です"})
		return
	}

	tokenChanged := false
	err := s.cfg.Update(func(c *Settings) {
		if body.Token != nil && strings.TrimSpace(*body.Token) != "" {
			c.Token = strings.TrimSpace(*body.Token)
			tokenChanged = true
		}
		if body.RemoLocalHost != nil {
			c.RemoLocalHost = strings.TrimSpace(*body.RemoLocalHost)
		}
		if body.Bind != nil && strings.TrimSpace(*body.Bind) != "" {
			c.Bind = strings.TrimSpace(*body.Bind)
		}
		if body.AccessKey != nil {
			c.AccessKey = strings.TrimSpace(*body.AccessKey)
		}
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "設定の保存に失敗: " + err.Error()})
		return
	}

	if tokenChanged {
		// Drop the cache so the next load reflects the new account.
		s.cloud.mu.Lock()
		s.cloud.cache, s.cloud.cacheAt = nil, time.Time{}
		s.cloud.mu.Unlock()
	}

	snap := s.cfg.Snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"bindChanged":  body.Bind != nil,
		"needsRestart": body.Bind != nil,
		"bind":         snap.Bind,
	})
}

func (s *Server) handleSendSignal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	app, sig, ok := s.cloud.findSignal(id)
	finish := s.history.Begin(app.ID)
	err := s.cloud.SendSignal(r.Context(), id)
	finish(HistoryEntry{ApplianceID: app.ID, Appliance: app.Nickname, Kind: "signal",
		Button: sig.Name, Client: clientName(r), Error: errText(err)})
	if err != nil {
		writeErr(w, err)
		return
	}
	resp := map[string]any{"ok": true, "rateLimit": s.cloud.RateLimit()}
	if ok {
		resp["applianceId"] = app.ID
		resp["power"] = s.notePower(app.ID, func(prev string) string { return signalGuess(app, sig, prev) })
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleButtonKind(w http.ResponseWriter, r *http.Request, kind string) {
	var body struct {
		Button string `json:"button"`
	}
	if err := decodeJSON(r, &body); err != nil || body.Button == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "button が指定されていません"})
		return
	}
	id := r.PathValue("id")
	app, _ := s.cloud.findAppliance(id)
	finish := s.history.Begin(id)
	err := s.cloud.SendButton(r.Context(), kind, id, body.Button)
	finish(HistoryEntry{ApplianceID: id, Appliance: app.Nickname, Kind: kind,
		Button: body.Button, Client: clientName(r), Error: errText(err)})
	if err != nil {
		writeErr(w, err)
		return
	}
	resp := map[string]any{"ok": true, "rateLimit": s.cloud.RateLimit()}
	// Preset lights report their own state; only the TV needs a guess.
	if kind == "tv" {
		resp["power"] = s.notePower(id, func(prev string) string { return tvGuess(body.Button, prev) })
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleLight(w http.ResponseWriter, r *http.Request) {
	s.handleButtonKind(w, r, "light")
}

func (s *Server) handleTV(w http.ResponseWriter, r *http.Request) {
	s.handleButtonKind(w, r, "tv")
}

func (s *Server) handleAircon(w http.ResponseWriter, r *http.Request) {
	var patch AirconPatch
	if err := decodeJSON(r, &patch); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "リクエストが不正です"})
		return
	}
	id := r.PathValue("id")
	finish := s.history.Begin(id)
	settings, err := s.cloud.SetAircon(r.Context(), id, patch)
	app, _ := s.cloud.findAppliance(id)
	e := HistoryEntry{ApplianceID: id, Appliance: app.Nickname, Kind: "aircon",
		Client: clientName(r), Error: errText(err)}
	if err == nil {
		after := airconState(settings)
		e.After = &after
	}
	finish(e)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "settings": settings, "rateLimit": s.cloud.RateLimit(),
	})
}

// --- Local API -------------------------------------------------------------

func (s *Server) handleLocalTest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Host string `json:"host"`
	}
	_ = decodeJSON(r, &body)
	if h := strings.TrimSpace(body.Host); h != "" {
		// Probe the candidate host without persisting it yet.
		probe := NewLocalClientForHost(h)
		if _, err := probe.Capture(r.Context()); err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusNoContent {
				// Reachable; it simply has no signal buffered. That is a pass.
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "Remo に接続できました。"})
				return
			}
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "Remo に接続できました。"})
		return
	}
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ホスト名が空です"})
}

func (s *Server) handleLocalCapture(w http.ResponseWriter, r *http.Request) {
	ir, err := s.local.Capture(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ir": ir})
}

func (s *Server) handleLocalSave(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string          `json:"name"`
		IR   json.RawMessage `json:"ir"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Name) == "" || len(body.IR) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "名前と信号データの両方が必要です"})
		return
	}
	sig := LocalSignal{
		ID:   fmt.Sprintf("ls%d", time.Now().UnixNano()),
		Name: strings.TrimSpace(body.Name),
		IR:   body.IR,
	}
	if err := s.cfg.Update(func(c *Settings) { c.LocalSignals = append(c.LocalSignals, sig) }); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存に失敗: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "signal": sig})
}

func (s *Server) handleLocalSend(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var ir json.RawMessage
	var name string
	for _, sig := range s.cfg.Snapshot().LocalSignals {
		if sig.ID == id {
			ir, name = sig.IR, sig.Name
			break
		}
	}
	if ir == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "信号が見つかりません"})
		return
	}
	finish := s.history.Begin("")
	err := s.local.Send(r.Context(), ir)
	finish(HistoryEntry{Appliance: "ローカル送信", Kind: "local", Button: name,
		Client: clientName(r), Error: errText(err)})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLocalDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := s.cfg.Update(func(c *Settings) {
		out := c.LocalSignals[:0]
		for _, sig := range c.LocalSignals {
			if sig.ID != id {
				out = append(out, sig)
			}
		}
		c.LocalSignals = out
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "削除に失敗: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
