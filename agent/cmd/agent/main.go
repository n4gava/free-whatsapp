// Command agent is the FreeWhatsapp agent: `install <token>`, `run` (the service) and `uninstall`.
// Run with no arguments as FreeWhatsapp-Setup-<token>[.exe] it acts as `install <token>`.
//
// Dev overrides: FREEWHATSAPP_ROOT replaces the install root; FREEWHATSAPP_NO_SERVICE=1 skips
// installing/removing the OS service.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"freewhatsapp/agent/link"
	"freewhatsapp/agent/manager"
	"freewhatsapp/agent/outbox"
	"freewhatsapp/agent/paths"
	"freewhatsapp/agent/qrpage"
	"freewhatsapp/agent/service"
	"freewhatsapp/agent/update"
	"freewhatsapp/agent/wa"
	"freewhatsapp/protocol"
)

// Set at build time via -ldflags -X.
var gatewayURL = "http://localhost:8080"

var tokenRe = regexp.MustCompile(`^[a-z2-7]{32}$`)

// Non-zero so Windows' restart-on-failure fires too (launchd KeepAlive and systemd Restart=always restart on any exit).
const exitRestartForUpdate = 75

const healthTimeout = 2 * time.Minute

// An update is committed only after the new build stays up this long (inside healthTimeout).
const healthMinUptime = time.Minute

const usage = "uso: freewhatsapp-agent install <token> | run | uninstall"

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	args := os.Args[1:]
	if len(args) == 0 {
		if tok, ok := paths.TokenFromExecutable(os.Args[0]); ok {
			args = []string{"install", tok}
		}
	}
	p, err := agentPaths()
	if err != nil {
		fail(err)
	}
	switch {
	case len(args) == 2 && args[0] == "install":
		err = install(p, args[1])
	case len(args) == 1 && args[0] == "run":
		err = run(p)
	case len(args) == 1 && args[0] == "uninstall":
		err = uninstall(p, false)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	slog.Error("agent", "err", err)
	os.Exit(1)
}

func agentPaths() (paths.Paths, error) {
	if root := os.Getenv("FREEWHATSAPP_ROOT"); root != "" {
		return paths.ForRoot(root, runtime.GOOS), nil
	}
	return paths.Default()
}

func noService() bool { return os.Getenv("FREEWHATSAPP_NO_SERVICE") == "1" }

func installService(p paths.Paths) error {
	if noService() {
		slog.Info("FREEWHATSAPP_NO_SERVICE=1: service not installed")
		return nil
	}
	return service.Install(service.Spec{Exec: p.Bin, Args: []string{"run"}, LogPath: filepath.Join(p.Root, "agent.log")})
}

func install(p paths.Paths, token string) error {
	if !tokenRe.MatchString(token) {
		return fmt.Errorf("token inválido %q", token)
	}
	_, err := paths.LoadState(p.State)
	if err == nil {
		return addConnection(p, token)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	res, err := enroll(token)
	if err != nil {
		return err
	}
	if res.ConnectionID == "" || res.ConnectionID != filepath.Base(res.ConnectionID) || strings.HasPrefix(res.ConnectionID, ".") {
		return fmt.Errorf("enroll: invalid connection id %q", res.ConnectionID)
	}
	if err := copyExecutable(p.Bin); err != nil {
		return err
	}
	if err := os.MkdirAll(p.Connection(res.ConnectionID), 0o700); err != nil {
		return err
	}
	// State last: once it exists a retried install takes the add-connection path.
	if err := paths.SaveState(p.State, paths.State{GatewayURL: gatewayURL, DeviceID: res.DeviceID, Credential: res.Credential}); err != nil {
		return err
	}
	if err := installService(p); err != nil {
		return err
	}
	fmt.Println("FreeWhatsapp instalado. A página do QR Code vai abrir no navegador.")
	return nil
}

type enrollResult struct {
	DeviceID     string `json:"device_id"`
	Credential   string `json:"credential"`
	ConnectionID string `json:"connection_id"`
}

func enroll(token string) (enrollResult, error) {
	var res enrollResult
	body, _ := json.Marshal(map[string]string{"token": token, "os": runtime.GOOS, "arch": runtime.GOARCH, "agent_version": update.Version})
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Post(strings.TrimRight(gatewayURL, "/")+"/agent/enroll", "application/json", bytes.NewReader(body))
	if err != nil {
		return res, fmt.Errorf("enroll: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return res, json.NewDecoder(resp.Body).Decode(&res)
	case http.StatusGone:
		fmt.Fprintln(os.Stderr, "link expirado ou já usado")
		os.Exit(1)
	}
	return res, fmt.Errorf("enroll: status %d", resp.StatusCode)
}

// copyExecutable installs the running binary at dst (atomic rename, 0755).
func copyExecutable(dst string) error {
	src, err := os.Executable()
	if err != nil {
		return err
	}
	if filepath.Clean(src) == filepath.Clean(dst) {
		return nil
	}
	bin, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, bin, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// addConnection hands the token to the running agent through the inbox and waits for its folder.
func addConnection(p paths.Paths, token string) error {
	before := map[string]bool{}
	if entries, err := os.ReadDir(p.ConnectionsDir); err == nil {
		for _, e := range entries {
			before[e.Name()] = true
		}
	}
	if err := os.MkdirAll(p.Inbox, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(p.Inbox, token), nil, 0o600); err != nil {
		return err
	}
	if err := installService(p); err != nil {
		return err
	}
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(time.Second) {
		entries, _ := os.ReadDir(p.ConnectionsDir)
		for _, e := range entries {
			if e.IsDir() && !before[e.Name()] {
				fmt.Println("Nova conexão adicionada. A página do QR Code vai abrir no navegador.")
				return nil
			}
		}
	}
	fmt.Fprintln(os.Stderr, "Aviso: a nova conexão ainda não apareceu; verifique se o agente está rodando.")
	return nil
}

// gatewayCall breaks the construction cycle: the manager needs the link, the link needs the manager.
type gatewayCall func(context.Context, protocol.Envelope) (protocol.Envelope, error)

func (f gatewayCall) Call(ctx context.Context, req protocol.Envelope) (protocol.Envelope, error) {
	return f(ctx, req)
}

func run(p paths.Paths) error {
	st, err := paths.LoadState(p.State)
	if err != nil {
		return fmt.Errorf("not installed: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// A crash-looping update never reaches the async check below: roll back before opening any store.
	if update.Overdue(p, healthTimeout) {
		rolledBack, err := update.HealthCheck(ctx, p, func() bool { return false }, healthTimeout, 0, nil)
		if err != nil {
			slog.Error("update health check", "err", err)
		}
		if rolledBack {
			slog.Error("update failed health check: rolled back, restarting")
			os.Exit(1)
		}
	}

	ob, err := outbox.Open(p.Outbox)
	if err != nil {
		return err
	}
	defer ob.Close()
	page, err := qrpage.Start(qrpage.OpenBrowser)
	if err != nil {
		return err
	}
	defer page.Close()
	slog.Info("agent started", "version", update.Version, "qr_page", page.URL())

	// lnk is assigned before any goroutine that uses it starts.
	var lnk *link.Link
	gw := gatewayCall(func(ctx context.Context, req protocol.Envelope) (protocol.Envelope, error) { return lnk.Call(ctx, req) })
	var mgr *manager.Manager
	open := func(ctx context.Context, dir, id string) (manager.WA, error) {
		s, err := wa.Open(ctx, dir, id, mgr, gw, page)
		if err != nil {
			return nil, err // not a typed-nil *wa.Session in the interface
		}
		return s, nil
	}
	onEmpty := func() {
		slog.Info("last connection revoked: uninstalling")
		signal.Ignore(os.Interrupt, syscall.SIGTERM) // the service stop must not race this cleanup
		page.Close()
		ob.Close()
		if err := uninstall(p, true); err != nil {
			slog.Error("uninstall", "err", err)
		}
		os.Exit(0)
	}
	mgr = manager.New(p, ob, gw, open, func() { lnk.Notify() }, onEmpty)
	lnk = link.New(st.GatewayURL, func() protocol.Hello {
		// From disk, not mgr.IDs(): the first hello precedes LoadAll, and folders whose session failed to open still need revokes.
		ids, err := p.ConnectionIDs()
		if err != nil {
			slog.Error("list connections", "err", err)
		}
		return protocol.Hello{Credential: st.Credential, AgentVersion: update.Version, OS: runtime.GOOS, Arch: runtime.GOARCH, Connections: ids}
	}, ob, mgr)
	trigger := make(chan struct{}, 1)
	mgr.SetUpdateTrigger(func() {
		select {
		case trigger <- struct{}{}:
		default:
		}
	})

	go func() {
		if err := lnk.Run(ctx); ctx.Err() == nil {
			fail(fmt.Errorf("link stopped: %w", err))
		}
	}()
	if err := mgr.LoadAll(ctx); err != nil {
		slog.Error("load connections", "err", err) // the others keep running
	}
	go func() {
		rolledBack, err := update.HealthCheck(ctx, p, lnk.Connected, healthTimeout, healthMinUptime, mgr.CloseAll)
		if err != nil {
			slog.Error("update health check", "err", err)
		}
		if rolledBack {
			slog.Error("update failed health check: rolled back, restarting")
			os.Exit(1)
		}
	}()
	go mgr.WatchInbox(ctx)
	go update.Loop(ctx, strings.TrimRight(gatewayURL, "/")+"/updates/manifest.json", st.DeviceID, p, trigger, time.Minute, 6*time.Hour, func() { os.Exit(exitRestartForUpdate) })

	<-ctx.Done()
	slog.Info("shutting down")
	mgr.CloseAll()
	return nil
}

// uninstall removes the service and the install root. From inside the service the root goes
// first, because stopping the service kills this process.
func uninstall(p paths.Paths, fromService bool) error {
	svc := func() error {
		if noService() {
			return nil
		}
		return service.Uninstall()
	}
	if fromService {
		err := os.RemoveAll(p.Root)
		return errors.Join(err, svc())
	}
	err := svc()
	return errors.Join(err, os.RemoveAll(p.Root))
}
