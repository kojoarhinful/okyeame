// Package desktop runs the local half of Okyeame: tray, popup, recording and indicator.
package desktop

import (
	"bufio"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"fyne.io/systray"
)

const addr = "127.0.0.1:47615"

//go:embed ui/index.html ui/style.css ui/app.js
var ui embed.FS

// The files of the browser window. They hold no secrets.
var pages = map[string]struct{ file, kind string }{
	"/":          {"ui/index.html", "text/html; charset=utf-8"},
	"/style.css": {"ui/style.css", "text/css; charset=utf-8"},
	"/app.js":    {"ui/app.js", "text/javascript; charset=utf-8"},
}

//go:embed icon.png
var icon []byte

type app struct {
	mu      sync.Mutex // guards the fields below
	cfg     Config
	rec     *recorder
	meeting string          // the meeting being recorded
	saving  map[string]bool // stopped meetings still being written up
	unsaved string          // a meeting whose stop failed, for retry
	problem string
	popup   *exec.Cmd
	wg      sync.WaitGroup // write-ups in progress

	op  sync.Mutex // one start or stop at a time
	key string     // secret the popup must present

	tickets map[string]bool // one-time codes for opening the browser window

	quit     chan struct{}
	quitOnce sync.Once
}

func runtimeDir() string {
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return d
	}
	return configDir()
}

// setState tells the indicator what to show.
func setState(s string) {
	_ = os.WriteFile(filepath.Join(runtimeDir(), "okyeame.state"), []byte(s), 0o600)
}

func Main(args []string) error {
	cfg := loadConfig()
	if len(args) >= 1 && args[0] == "setup" {
		server := ""
		token := ""
		if len(args) >= 2 {
			server = args[1]
		}
		if len(args) >= 3 {
			token = args[2]
		}
		if server == "" {
			fmt.Print("server url: ")
			var line string
			if _, err := fmt.Scanln(&line); err != nil {
				return err
			}
			server = strings.TrimSpace(line)
		}
		if token == "" {
			fmt.Print("token: ")
			var line string
			if _, err := fmt.Scanln(&line); err != nil {
				return err
			}
			token = strings.TrimSpace(line)
		}
		cfg = Config{Server: server, Token: token}
		if err := cfg.check(); err != nil {
			return err
		}
		if len(cfg.Token) > 0 && len(cfg.Token) < 16 {
			return errors.New("token must be at least 16 characters")
		}
		return saveConfig(cfg)
	}
	// The fixed port doubles as the single-instance lock.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return errors.New("Okyeame is already running")
	}
	_ = os.MkdirAll(configDir(), 0o700)
	key, err := randomHex()
	if err != nil {
		return err
	}
	a := &app{cfg: cfg, key: key, saving: map[string]bool{}, tickets: map[string]bool{}, quit: make(chan struct{})}
	setState("idle")
	srv := &http.Server{Handler: a.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	go a.listenSocket()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; a.shutdown() }()

	finish := func() {
		a.stop("") // never leave a meeting half finished
		a.wg.Wait()
		setState("idle")
		a.closePopup()
	}
	// On GNOME the extension is the whole interface. A tray icon or a browser
	// window there would be a second, worse copy of it.
	if isGNOME() {
		fmt.Println("Okyeame is running. Click its top-bar icon, or press Ctrl+C to quit.")
		if _, err := os.Stat(filepath.Join(runtimeDir(), "okyeame-extension")); err != nil {
			fmt.Println("The top-bar extension has not started. Run: gnome-extensions info okyeame@kojoarhinful.github.io")
		}
		<-a.quit
		finish()
		return nil
	}
	go runIndicator(a.recording)
	fmt.Println("Okyeame is running. Click the tray icon, or press Ctrl+C to quit.")
	go func() { <-a.quit; systray.Quit() }()
	systray.Run(a.tray, finish)
	return nil
}

func isGNOME() bool {
	return strings.Contains(strings.ToUpper(os.Getenv("XDG_CURRENT_DESKTOP")), "GNOME")
}

func (a *app) shutdown() { a.quitOnce.Do(func() { close(a.quit) }) }

func (a *app) tray() {
	systray.SetIcon(icon)
	systray.SetTooltip("Okyeame")
	open := systray.AddMenuItem("Open Okyeame", "")
	quit := systray.AddMenuItem("Quit", "")
	go func() {
		for {
			select {
			case <-open.ClickedCh:
				a.openPopup()
			case <-quit.ClickedCh:
				a.shutdown()
				return
			}
		}
	}()
}

// listenSocket gives the GNOME extension the key for the local API. The socket
// sits in the user's private runtime folder and is readable only by them.
func (a *app) listenSocket() {
	path := filepath.Join(runtimeDir(), "okyeame.sock")
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return
	}
	_ = os.Chmod(path, 0o600)
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			line, _ := bufio.NewReader(io.LimitReader(conn, 64)).ReadString('\n')
			if strings.TrimSpace(line) == "key" {
				_, _ = io.WriteString(conn, a.key+"\n")
			}
		}()
	}
}

func (a *app) closePopup() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.popup != nil {
		_ = a.popup.Process.Kill()
		a.popup = nil
	}
}

// openPopup shows a small app window, falling back to the default browser.
func (a *app) openPopup() {
	// Other users can read a browser's command line, so the link holds a code
	// that works once, never the key itself.
	ticket, err := randomHex()
	if err != nil {
		return
	}
	link := "http://" + addr + "/#" + ticket
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.popup != nil {
		return
	}
	a.tickets[ticket] = true
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser", "brave-browser", "microsoft-edge"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		args := []string{"--app=" + link, "--window-size=400,640", "--window-position=2000,40", "--ozone-platform=x11", "--class=okyeame", "--no-first-run"}
		// Snap builds cannot use a profile in a hidden folder.
		if real, _ := filepath.EvalSymlinks(path); !strings.Contains(path, "/snap/") && !strings.HasSuffix(real, "/snap") {
			args = append(args, "--user-data-dir="+filepath.Join(configDir(), "browser"))
		}
		cmd := exec.Command(path, args...)
		if cmd.Start() != nil {
			continue
		}
		a.popup = cmd
		go func() {
			_ = cmd.Wait()
			a.mu.Lock()
			if a.popup == cmd {
				a.popup = nil
			}
			a.mu.Unlock()
		}()
		return
	}
	_ = exec.Command("xdg-open", link).Start()
}

func randomHex() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// redeem uses up a one-time code.
func (a *app) redeem(ticket string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	ok := a.tickets[ticket]
	delete(a.tickets, ticket)
	return ok
}

func (a *app) recording() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rec != nil
}

func (a *app) start(title string) error {
	a.op.Lock()
	defer a.op.Unlock()
	if a.recording() {
		return errors.New("already listening")
	}
	a.mu.Lock()
	cfg := a.cfg
	a.problem = ""
	a.mu.Unlock()
	var m struct {
		ID string `json:"id"`
	}
	if err := call(cfg, "/api/meetings", map[string]string{"title": title}, &m); err != nil {
		return err
	}
	rec, err := startRecorder(cfg, m.ID, func(s string) {
		a.mu.Lock()
		if s != "" || strings.HasPrefix(a.problem, "Audio is not reaching") {
			a.problem = s
		}
		a.mu.Unlock()
	})
	if err != nil {
		_ = call(cfg, "/api/meetings/"+m.ID+"/stop", nil, nil)
		return err
	}
	a.mu.Lock()
	a.rec, a.meeting = rec, m.ID
	a.mu.Unlock()
	setState("listening")
	return nil
}

// stop switches the microphone off at once, then uploads what is left and asks
// for the summary in the background. retry names a meeting whose stop failed.
func (a *app) stop(retry string) {
	a.op.Lock()
	defer a.op.Unlock()
	a.mu.Lock()
	rec, id, cfg := a.rec, a.meeting, a.cfg
	if rec == nil {
		id = ""
		if retry != "" && retry == a.unsaved {
			id = retry
		}
	}
	if id == "" {
		a.mu.Unlock()
		return
	}
	a.rec, a.meeting, a.problem = nil, "", ""
	if a.unsaved == id {
		a.unsaved = ""
	}
	a.saving[id] = true
	a.mu.Unlock()
	if rec != nil {
		rec.halt()
	}
	setState("idle")

	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		if rec != nil {
			rec.wait()
		}
		// Writing the summary can take the server a couple of minutes.
		err := callWith(&http.Client{Timeout: 4 * time.Minute}, cfg, "/api/meetings/"+id+"/stop", nil, nil)
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.saving, id)
		if err != nil {
			a.unsaved, a.problem = id, "Could not save the meeting: "+err.Error()
		}
	}()
}

func call(cfg Config, path string, body, out any) error {
	return callWith(&http.Client{Timeout: 30 * time.Second}, cfg, path, body, out)
}

func callWith(client *http.Client, cfg Config, path string, body, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, cfg.Server+path, strings.NewReader(string(b)))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return errors.New("cannot reach the server")
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		var e struct{ Error string }
		_ = json.NewDecoder(res.Body).Decode(&e)
		return fmt.Errorf("server: %s %s", res.Status, e.Error)
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		v = map[string]string{"error": err.Error()}
	}
	_ = json.NewEncoder(w).Encode(v)
}

// handler serves the popup. Only local requests carrying the key are accepted.
func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	for path, page := range pages {
		pattern := "GET " + path
		if path == "/" {
			pattern += "{$}"
		}
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
			w.Header().Set("Content-Type", page.kind)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			b, _ := ui.ReadFile(page.file)
			_, _ = w.Write(b)
		})
	}
	mux.HandleFunc("POST /local/session", func(w http.ResponseWriter, r *http.Request) {
		ticket, _ := io.ReadAll(io.LimitReader(r.Body, 64))
		if !a.redeem(string(ticket)) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, a.key)
	})
	mux.HandleFunc("GET /local/state", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		saving := []string{}
		for id := range a.saving {
			saving = append(saving, id)
		}
		reply(w, map[string]any{"recording": a.rec != nil, "meeting": a.meeting, "problem": a.problem,
			"saving": saving, "unsaved": a.unsaved,
			"server": a.cfg.Server, "has_token": a.cfg.Token != ""}, nil)
	})
	mux.HandleFunc("POST /local/start", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Title string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		reply(w, map[string]bool{"ok": true}, a.start(req.Title))
	})
	mux.HandleFunc("POST /local/stop", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		a.stop(req.ID)
		reply(w, map[string]bool{"ok": true}, nil)
	})
	mux.HandleFunc("POST /local/quit", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]bool{"ok": true}, nil)
		a.shutdown()
	})
	mux.HandleFunc("POST /local/config", func(w http.ResponseWriter, r *http.Request) {
		var c Config
		_ = json.NewDecoder(r.Body).Decode(&c)
		a.mu.Lock()
		defer a.mu.Unlock()
		err := c.check()
		if a.rec != nil || len(a.saving) > 0 || a.unsaved != "" {
			err = errors.New("stop the meeting first")
		}
		if err == nil && c.Token == "" && c.Server == a.cfg.Server {
			c.Token = a.cfg.Token
		}
		if err == nil {
			err = saveConfig(c)
		}
		if err == nil {
			a.cfg = c
		}
		reply(w, map[string]bool{"ok": true}, err)
	})
	mux.Handle("/api/", &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		a.mu.Lock()
		cfg := a.cfg
		a.mu.Unlock()
		u, err := url.Parse(cfg.Server)
		if err != nil {
			return
		}
		p.SetURL(u)
		p.Out.Header.Del("X-Okyeame-Key")
		p.Out.Header.Set("Authorization", "Bearer "+cfg.Token)
	}})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, public := pages[r.URL.Path]
		public = public || r.URL.Path == "/local/session"
		keyed := subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Okyeame-Key")), []byte(a.key)) == 1
		if r.Host != addr || (!public && !keyed) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
