package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/rs/zerolog"
	"golang.design/x/clipboard"

	"github.com/schwagner/mtx/internal/config"
	"github.com/schwagner/mtx/internal/core"
	"github.com/schwagner/mtx/internal/debuglog"
	"github.com/schwagner/mtx/internal/editor"
	emojiwidth "github.com/schwagner/mtx/internal/emoji"
	"github.com/schwagner/mtx/internal/export"
	"github.com/schwagner/mtx/internal/matrix"
	"github.com/schwagner/mtx/internal/notify"
	"github.com/schwagner/mtx/internal/ui"
	"github.com/schwagner/mtx/internal/ui/messages"
	"github.com/schwagner/mtx/internal/ui/styles"
	"github.com/schwagner/mtx/internal/ui/workspace"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if debugFile, err := debuglog.Init(); err != nil {
		fmt.Fprintf(os.Stderr, "mtx: could not open debug log: %v\n", err)
	} else if debugFile != nil {
		defer debugFile.Close()
	}
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "--version", "-v", "version":
		fmt.Printf("mtx %s (commit %s, built %s)\n", version, commit, date)
		return
	case "--help", "-h", "help":
		printHelp()
		return
	case "logout":
		err = logout()
	case "":
		err = run()
	default:
		err = fmt.Errorf("unknown command %q (see mtx --help)", cmd)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func printHelp() {
	fmt.Print(`mtx - a terminal Matrix client

Usage:
  mtx            Start (logs in and verifies this device on first run)
  mtx logout     Log out this device and delete its local data
  mtx --version  Print the version

Files:
  ~/.config/mtx/config.toml   Settings and themes (same format as slk)
  ~/.local/share/mtx/         Account, encryption keys and message cache
  ~/.cache/mtx/mtx.log        Client log
  ~/.cache/mtx/images/        Image cache (decrypted)
`)
}

// pickleKey returns the key that encrypts the Olm/Megolm secrets in the
// database, creating it on first run.
func pickleKey(dataDir string) ([]byte, error) {
	path := filepath.Join(dataDir, "pickle.key")
	if key, err := os.ReadFile(path); err == nil && len(key) == 32 {
		return key, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, os.WriteFile(path, key, 0o600)
}

func openBackend() (*matrix.Backend, error) {
	dataDir := xdgData()
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("creating data dir: %w", err)
	}
	cacheDir := xdgCache()
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("creating cache dir: %w", err)
	}
	logFile, err := os.OpenFile(filepath.Join(cacheDir, "mtx.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening log: %w", err)
	}
	level := zerolog.InfoLevel
	if os.Getenv("MTX_DEBUG") != "" {
		level = zerolog.DebugLevel
	}
	logger := zerolog.New(logFile).Level(level).With().Timestamp().Logger()
	// The standard logger (used by the shared TUI packages) must never
	// write to the terminal under the TUI.
	log.SetOutput(logFile)

	key, err := pickleKey(dataDir)
	if err != nil {
		return nil, fmt.Errorf("loading pickle key: %w", err)
	}
	return matrix.Open(filepath.Join(dataDir, "mtx.db"), key, logger)
}

func logout() error {
	b, err := openBackend()
	if err != nil {
		return err
	}
	ctx := context.Background()
	userID, err := b.Load(ctx)
	if err != nil {
		return err
	}
	dataDir := xdgData()
	if userID == "" {
		b.Stop()
		fmt.Printf("Not logged in (no account in %s).\n", dataDir)
		return nil
	}
	// The local data is the only way to end the session from here, so
	// it stays until the server has ended it.
	if err := b.Logout(ctx); err != nil {
		b.Stop()
		hint := "remove the session in another client"
		if u := b.AccountManagementURL(ctx); u != "" {
			hint = "remove the session at " + u
		}
		return fmt.Errorf("server logout failed: %w\nLocal data kept in %s; run mtx logout again, or %s and delete that directory", err, dataDir, hint)
	}
	b.Stop()
	for _, name := range []string{"mtx.db", "mtx.db-wal", "mtx.db-shm", "pickle.key"} {
		_ = os.Remove(filepath.Join(dataDir, name))
	}
	_ = os.RemoveAll(imageCacheDir())
	fmt.Println("Logged out and removed local data.")
	return nil
}

func run() error {
	configPath := filepath.Join(xdgConfig(), "config.toml")
	cfg, err := config.Load(configPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}

	b, err := openBackend()
	if err != nil {
		return err
	}
	defer b.Stop()
	b.TimestampFormat = cfg.Appearance.TimestampFormat
	b.DownloadDir = cfg.General.DownloadDir
	b.RecentEmojiPath = filepath.Join(xdgData(), "recent-emoji.json")
	if cfg.Notifications.Enabled {
		b.Notifier = notify.New(true, cfg.Notifications.NotifyCommand)
	}

	// Login and verification prompt on the plain terminal, so they run
	// before anything that queries the terminal: those queries read
	// replies from stdin and would swallow typed input.
	ctx := context.Background()
	userID, err := b.Load(ctx)
	if err != nil {
		return fmt.Errorf("loading account: %w", err)
	}
	p := newPrompter()
	password := ""
	if userID == "" {
		if password, err = login(ctx, b, p); err != nil {
			return err
		}
	}
	if err := verify(ctx, b, p, password); err != nil {
		return err
	}

	styles.LoadCustomThemes(os.DirFS(filepath.Join(xdgConfig(), "themes")))
	// Before the first Apply: every Apply reads it, theme switches too.
	styles.SetTransparentBackground(cfg.Appearance.TransparentBackground)
	styles.Apply(cfg.Appearance.Theme, cfg.Theme)
	// The date-token clock follows timestamp_format, like message stamps.
	messages.SetDateTokenTimeLayout(cfg.Appearance.TimestampFormat)
	emojiwidth.SetImageMode(false, cfg.Appearance.EmojiCells)

	clipboardOK := true
	useWayland := false
	if IsWayland() {
		useWayland = HasWlPaste()
		clipboardOK = useWayland
	} else if err := clipboard.Init(); err != nil {
		log.Printf("clipboard init failed: %v", err)
		clipboardOK = false
	}

	app := ui.NewApp()
	applyUISettings(app, uiSettings{
		TimestampFormat:  cfg.Appearance.TimestampFormat,
		TypingIndicators: cfg.Animations.TypingIndicators,
		StaleAfter:       time.Duration(cfg.Sidebar.HideInactiveAfterDays) * 24 * time.Hour,
		MouseWheelLines:  cfg.Appearance.MouseWheelLines,
		ColoredUsernames: cfg.Appearance.ColoredUsernames,
		ThemeOverrides:   cfg.Theme,
	})
	images := setupImages(cfg, app, b)
	app.SetClipboardAvailable(clipboardOK)
	app.SetClipboardWriter(newClipboardWriter(runtime.GOOS, os.Getenv, writeMacOSClipboard))
	desktop := core.DesktopServiceFuncs{
		Open:          launchOS,
		ReadClipboard: nativeClipboardRead,
		Stat:          os.Stat,
		SaveThread:    export.SaveThread,
	}
	if useWayland {
		desktop.ReadClipboard = WaylandClipboardReader()
	}
	app.SetDesktopService(core.NewDesktopService(desktop))
	app.SetEditorService(core.NewEditorService(editor.WriteDraft, editor.Edit, editor.TakeDraft))
	if ed, ok := ui.ResolveEditor(cfg.Compose.Editor); ok {
		app.SetComposeEditor(ed)
	}
	app.SetComposeVimMode(cfg.Compose.VimMode)
	app.SetShowWorkspaceRail(cfg.Appearance.ShowWorkspaceRail)
	app.SetShowJumpOverlay(cfg.EffectiveShowJumpOverlay())
	app.SetSettingsService(core.NewSettingsService(func(string, string, core.ThemeScope) {}, func(int) {}))
	avatars := setupAvatars(app, b, images.fetcher, images.proto)
	b.Wire(app)

	me := b.UserID()
	_, server, _ := me.Parse()
	app.SetLoadingWorkspaces([]string{server})
	app.SetWorkspaces([]workspace.WorkspaceItem{{
		ID:       string(me),
		Name:     server,
		Initials: workspace.WorkspaceInitials(server),
	}})

	prog := tea.NewProgram(app, tea.WithOutput(images.output))
	b.SetSender(prog.Send)
	if avatars != nil {
		avatars.SetOnReady(func(userID string) { prog.Send(messages.AvatarReadyMsg{UserID: userID}) })
	}
	// Fetched images report back to the program, which exists only now.
	app.SetImageContext(images.context(prog.Send))
	go func() {
		// Restarts show the rooms already in the database right away.
		// After a fresh login there are none until the initial sync,
		// which can take a while on big accounts.
		if !b.HasRooms(ctx) {
			waitCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			_ = b.WaitSynced(waitCtx)
			cancel()
		}
		ready, err := b.Workspace(ctx)
		if err != nil {
			log.Printf("building workspace: %v", err)
			prog.Send(ui.WorkspaceFailedMsg{TeamName: server})
			return
		}
		// The rail lists Home and the spaces, known now that the rooms
		// are loaded.
		prog.Send(ui.WorkspacesChangedMsg{Items: b.RailItems()})
		prog.Send(ready)
	}()
	_, err = prog.Run()
	return err
}
