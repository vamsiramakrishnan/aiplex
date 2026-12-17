package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

//go:embed voice/index.html voice/*.js voice/voice.css
var voiceAssets embed.FS

const voicePath = "/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent"

var (
	voicePointID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	voiceModelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,255}$`)
)

func voiceCmd() *cobra.Command {
	var model, resource, mode string
	var noOpen, printPrompt bool
	cmd := &cobra.Command{
		Use:   "voice <access-point> --model <model>",
		Short: "Dictate a prompt or talk to Gemini Live through an access point",
		Long: `Open a local microphone and playback page. Start opens a metered
Gemini Live session through the selected AIPlex access point. Both modes
can incur charges. Review the transcript before using it in Antigravity.
The page cannot run commands or approve agent actions.

The browser never receives your AIPlex token. Keep the local link private.
Press Ctrl+C to stop. With --print, Return prompt writes your reviewed
text to stdout once and exits. No audio files are created.`,
		Example: `  aiplex voice team --model projects/PROJECT/locations/REGION/publishers/google/models/MODEL
  aiplex voice team --model MODEL --setup-model projects/PROJECT/locations/REGION/publishers/google/models/MODEL --mode live`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			point := args[0]
			if !voicePointID.MatchString(point) || (mode != "dictate" && mode != "live") {
				return usageError("invalid voice access point or mode", "Use an access point ID and --mode dictate or --mode live.")
			}
			selector, setup, err := voiceModels(model, resource)
			if err != nil {
				return err
			}
			cfg, err := onboardingConfig()
			if err != nil {
				return err
			}
			target, err := resolveConfigTarget(cfg, true)
			if err != nil || target.Token == "" {
				return usageError("voice requires a signed-in AIPlex identity", "Run aiplex login for the selected deployment.")
			}
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			return launchVoice(ctx, cmd, target, point, selector, setup, mode, noOpen, printPrompt)
		},
	}
	cmd.Flags().StringVar(&model, "model", "", "Access point model name or full Vertex model resource")
	cmd.Flags().StringVar(&resource, "setup-model", "", "Vertex model resource for setup when --model is a short name")
	cmd.Flags().StringVar(&mode, "mode", "dictate", "Initial mode (dictate or live)")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "Print a private local link instead of launching a browser")
	cmd.Flags().BoolVar(&printPrompt, "print", false, "Return one reviewed prompt on stdout and send the link to stderr")
	return cmd
}

// The access point selects a short model name. Vertex expects a resource
// in setup. Never infer a cloud project or region from the CLI login.
func voiceModels(model, resource string) (string, string, error) {
	if resource == "" {
		resource = model
		model = model[strings.LastIndex(model, "/")+1:]
	}
	p := strings.Split(resource, "/")
	if !voiceModelID.MatchString(model) || len(p) != 8 ||
		p[0] != "projects" || !voicePointID.MatchString(p[1]) ||
		p[2] != "locations" || !voicePointID.MatchString(p[3]) ||
		p[4] != "publishers" || p[5] != "google" || p[6] != "models" || p[7] != model {
		return "", "", usageError("voice requires a matching Gemini Live model", "Set --model to projects/PROJECT/locations/REGION/publishers/google/models/MODEL or the matching name with --setup-model.")
	}
	return model, resource, nil
}

type voicePage struct {
	host, key, endpoint, token, model string
	returned                          chan string // nil unless --print
	mu                                sync.Mutex
	busy, reviewable                  bool
	// Heartbeats for the browser and gateway sockets. Zero fields use
	// modelapi.DefaultWebSocketLiveness; tests shorten them.
	browserLiveness, upstreamLiveness modelapi.WebSocketLiveness
}

func launchVoice(ctx context.Context, cmd *cobra.Command, t target, point, model, resource, mode string, noOpen, printPrompt bool) error {
	key, err := randomPKCE32()
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("open local voice page: %w", err)
	}
	defer func() { _ = listener.Close() }()
	base, err := validateProxyTargetURL(t.URL)
	if err != nil {
		return errors.New("invalid voice destination")
	}
	base.Scheme = map[string]string{"https": "wss", "http": "ws"}[base.Scheme]
	endpoint := base.JoinPath("ap", point, voicePath)
	endpoint.RawQuery = url.Values{"model": {model}}.Encode()
	page := &voicePage{host: listener.Addr().String(), key: key, endpoint: endpoint.String(), model: resource, token: t.Token}
	fragment := url.Values{"key": {key}, "model": {model}, "point": {point}, "mode": {mode}}
	linkOut := cmd.OutOrStdout()
	if printPrompt {
		page.returned = make(chan string, 1)
		fragment.Set("print", "1")
		linkOut = cmd.ErrOrStderr()
	}
	link := "http://" + page.host + "/#" + fragment.Encode()
	server := &http.Server{Handler: page, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: voiceServerRead, IdleTimeout: 30 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	stopped := make(chan error, 1)
	go func() { stopped <- server.Serve(listener) }()
	defer func() {
		timeout, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(timeout)
	}()
	if noOpen || openBrowser(link) != nil {
		if _, err := fmt.Fprintln(linkOut, link); err != nil {
			return fmt.Errorf("print local voice link: %w", err)
		}
	}
	_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "AIPlex Voice · Keep the local page private. Press Ctrl+C to stop. If the page does not open, restart with --no-open.")
	select {
	case <-ctx.Done():
		if printPrompt {
			return errors.New("voice cancelled without returning a prompt")
		}
		return nil
	case text := <-page.returned:
		_, err := fmt.Fprintln(cmd.OutOrStdout(), text)
		return err
	case err := <-stopped:
		return err
	}
}

func (p *voicePage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != p.host || r.URL.RawPath != "" || r.URL.IsAbs() {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Permissions-Policy", "microphone=(self), camera=(), geolocation=()")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self' ws://"+p.host+"; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	switch r.URL.Path {
	case "/session", "/prompt":
		if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != "http://"+p.host {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Path == "/prompt" {
			p.returnPrompt(w, r)
		} else {
			p.openSession(w, r)
		}
	case "/", "/app.js", "/voice.css", "/audio.js", "/worklet.js":
		if r.Method != "GET" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var data []byte
		var err error
		switch r.URL.Path {
		case "/":
			// The page carries the relay's limits (voice_limits.go).
			data, err = voiceIndex()
			h.Set("Content-Type", "text/html; charset=utf-8")
		case "/voice.css":
			h.Set("Content-Type", "text/css; charset=utf-8")
		default:
			h.Set("Content-Type", "text/javascript; charset=utf-8")
		}
		if data == nil && err == nil {
			data, err = voiceAssets.ReadFile("voice" + r.URL.Path)
		}
		if err != nil {
			http.Error(w, "voice page unavailable", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(data)
	default:
		http.NotFound(w, r)
	}
}

func (p *voicePage) returnPrompt(w http.ResponseWriter, r *http.Request) {
	if p.returned == nil || r.Method != http.MethodPost || r.Header.Get("X-AIPlex-Voice") != p.key {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, voicePromptBytes))
	if err != nil || !utf8.Valid(b) || strings.TrimSpace(string(b)) == "" || strings.ContainsRune(string(b), 0) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.busy || !p.reviewable {
		w.WriteHeader(http.StatusConflict)
		return
	}
	p.busy = true // one return per invocation
	w.WriteHeader(http.StatusNoContent)
	p.returned <- string(b)
}

func (p *voicePage) openSession(w http.ResponseWriter, r *http.Request) {
	mode := r.URL.Query().Get("mode")
	sub := websocket.Subprotocols(r)
	if (mode != "dictate" && mode != "live") || r.URL.RawQuery != "mode="+mode || len(sub) != 1 || sub[0] != "aiplex."+p.key {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	p.mu.Lock()
	if p.busy {
		p.mu.Unlock()
		w.WriteHeader(http.StatusConflict)
		return
	}
	p.busy, p.reviewable = true, false
	p.mu.Unlock()
	upgrader := websocket.Upgrader{HandshakeTimeout: 5 * time.Second, Subprotocols: sub}
	client, err := upgrader.Upgrade(w, r, nil)
	ok := false
	if err == nil {
		defer func() { _ = client.Close() }()
		ok = p.relay(r.Context(), client, mode)
	}
	p.mu.Lock()
	p.busy, p.reviewable = false, ok
	p.mu.Unlock()
	if ok {
		_ = voiceMessage(client, "done", "")
		_ = client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	}
}
