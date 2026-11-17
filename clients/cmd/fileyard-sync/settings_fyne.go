//go:build cgo && (linux || windows)

package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"image/color"
	"os"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/greenlogles/fileyard/clients/ui"
)

// The settings window is one Fyne app on Windows and Linux, so the two
// platforms get the same screens and a fix lands on both. It runs in its own
// process (--desktop-ui), never in the daemon: Fyne owns the main thread of
// the process it runs in, and so does the tray. Like the tray, it reaches
// the daemon only through the loopback control API.

//go:embed appicon.png
var appIconPNG []byte

func runDesktopUI(dir string) error {
	// Checked here because Fyne does not fail without one: it logs that GLFW
	// could not start and runs an event loop with no window, forever, so
	// openSettings would never see it exit and never fall back.
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return errors.New("no display to open a window on")
	}
	client, err := ui.DialConfig(dir)
	if err != nil {
		return fmt.Errorf("find running sync client: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	alive := client.Alive(ctx)
	cancel()
	if !alive {
		return errors.New("the sync client is not running")
	}
	newSettingsApp(client).run()
	return nil
}

type settingsApp struct {
	client *ui.LocalClient
	app    fyne.App
	w      fyne.Window

	// Account tab.
	status                 *widget.Label
	accountBox             *fyne.Container
	signInBox, signedInBox *fyne.Container
	waitingBox             *fyne.Container
	serverInput            *widget.Entry
	tokenInput             *widget.Entry
	signInButton           *widget.Button
	account, server        *widget.Label

	// Folders tab.
	mountList     *widget.List
	selected      int
	progress      *widget.ProgressBar
	progressBusy  *widget.ProgressBarInfinite
	progressLabel *widget.Label
	spaceSelect   *widget.Select
	modeSelect    *widget.Select
	localPath     *widget.Entry
	prefix        *widget.Entry
	pauseButton   *widget.Button

	// Activity tab.
	debug        *widget.Check
	autoscroll   *widget.Check
	logs         *widget.TextGrid
	logScroll    *container.Scroll
	logPath      *widget.Label
	settingDebug bool

	spaceViews []ui.SpaceView
	mountViews []ui.MountView
	last       ui.StatusReport
	signInURL  string
	shownErr   string
	lastErr    string
	setupShown bool
	polling    bool
}

const (
	modeSyncLabel    = "Always available — keep real files on this computer"
	modeVirtualLabel = "Online only — download a file when you open it"
)

func newSettingsApp(c *ui.LocalClient) *settingsApp {
	return &settingsApp{client: c, selected: -1}
}

func (s *settingsApp) run() {
	s.build(app.NewWithID("app.fileyard.sync"))
	stop := make(chan struct{})
	s.w.SetOnClosed(func() { close(stop) })
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				fyne.Do(s.poll)
			case <-stop:
				return
			}
		}
	}()
	s.refresh()
	s.w.ShowAndRun()
}

// build creates the window. Split from run so a test can build it on Fyne's
// software test driver.
func (s *settingsApp) build(a fyne.App) {
	s.app = a
	icon := fyne.NewStaticResource("fileyard.png", appIconPNG)
	s.app.SetIcon(icon)
	s.app.Settings().SetTheme(fileyardTheme{})
	s.w = s.app.NewWindow("FileYard Sync")
	s.w.SetIcon(icon)
	s.w.SetContent(container.NewAppTabs(
		container.NewTabItem("Account", container.NewPadded(s.accountPage())),
		container.NewTabItem("Folders", container.NewPadded(s.foldersPage())),
		container.NewTabItem("Activity", container.NewPadded(s.activityPage())),
	))
	s.w.Resize(fyne.NewSize(900, 680))
}

// fileyardTheme is Fyne's default theme, light or dark as the system is,
// with the logo's teal as the accent instead of Fyne's blue.
type fileyardTheme struct{}

var (
	teal      = color.NRGBA{R: 0x16, G: 0x7D, B: 0x77, A: 0xFF}
	tealLight = color.NRGBA{R: 0x2F, G: 0xB3, B: 0xA9, A: 0xFF}
)

func (fileyardTheme) Color(n fyne.ThemeColorName, v fyne.ThemeVariant) color.Color {
	accent := teal
	if v == theme.VariantDark {
		accent = tealLight
	}
	switch n {
	case theme.ColorNamePrimary, theme.ColorNameHyperlink:
		return accent
	case theme.ColorNameFocus:
		return color.NRGBA{R: accent.R, G: accent.G, B: accent.B, A: 0x7F}
	case theme.ColorNameSelection:
		return color.NRGBA{R: accent.R, G: accent.G, B: accent.B, A: 0x3F}
	}
	return theme.DefaultTheme().Color(n, v)
}

func (fileyardTheme) Font(s fyne.TextStyle) fyne.Resource     { return theme.DefaultTheme().Font(s) }
func (fileyardTheme) Icon(n fyne.ThemeIconName) fyne.Resource { return theme.DefaultTheme().Icon(n) }
func (fileyardTheme) Size(n fyne.ThemeSizeName) float32       { return theme.DefaultTheme().Size(n) }

// --- layout -----------------------------------------------------------------

func wrapped(text string) *widget.Label {
	l := widget.NewLabel(text)
	l.Wrapping = fyne.TextWrapWord
	return l
}

func heading(text string) *widget.Label {
	return widget.NewLabelWithStyle(text, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
}

func (s *settingsApp) accountPage() fyne.CanvasObject {
	s.status = widget.NewLabel("Connecting to FileYard Sync…")

	s.serverInput = widget.NewEntry()
	s.serverInput.SetPlaceHolder("https://files.example.com")
	s.signInButton = widget.NewButton("Sign in with your browser", s.signInWithBrowser)
	s.signInButton.Importance = widget.HighImportance
	s.waitingBox = container.NewVBox(
		wrapped("Waiting for your browser… Finish signing in there, then come back."),
		container.NewHBox(
			widget.NewButton("Open the sign-in page again", s.reopenSignIn),
			widget.NewButton("Cancel", s.cancelSignIn),
		),
	)
	s.waitingBox.Hide()
	s.tokenInput = widget.NewPasswordEntry()
	s.signInBox = container.NewVBox(
		heading("Connect this computer to your FileYard server"),
		widget.NewForm(widget.NewFormItem("Server address", s.serverInput)),
		container.NewHBox(s.signInButton),
		wrapped("Your server's sign-in page opens in your browser, with two-factor and single sign-on if your account uses them. "+
			"This app never sees your password; it receives a device token you can revoke in the web interface."),
		s.waitingBox,
		widget.NewSeparator(),
		wrapped("Or connect with an app token from Settings, Connect a device:"),
		widget.NewForm(widget.NewFormItem("App token", s.tokenInput)),
		container.NewHBox(widget.NewButton("Connect with app token", s.signInWithToken)),
	)

	s.account = widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	s.server = widget.NewLabel("")
	s.signedInBox = container.NewVBox(
		heading("Signed in"),
		s.account, s.server,
		container.NewHBox(widget.NewButton("Sign out", s.signOut)),
		wrapped("Signing out stops syncing. Downloaded files stay on this computer."),
	)
	s.signedInBox.Hide()

	s.accountBox = container.NewVBox(s.status, s.signInBox, s.signedInBox)
	return container.NewVScroll(s.accountBox)
}

func (s *settingsApp) foldersPage() fyne.CanvasObject {
	s.mountList = widget.NewList(
		func() int { return len(s.mountViews) },
		func() fyne.CanvasObject {
			title := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
			title.Truncation = fyne.TextTruncateEllipsis
			sub := widget.NewLabel("")
			sub.Truncation = fyne.TextTruncateEllipsis
			return container.NewVBox(title, sub)
		},
		func(id widget.ListItemID, o fyne.CanvasObject) {
			if id >= len(s.mountViews) {
				return
			}
			m := s.mountViews[id]
			box := o.(*fyne.Container)
			title := m.SpaceName
			if m.Prefix != "" {
				title += " / " + m.Prefix
			}
			title += " — " + mountStateText(m)
			sub := m.LocalPath
			if len(m.Issues) > 0 {
				sub += fmt.Sprintf(" — %d need attention", len(m.Issues))
			}
			box.Objects[0].(*widget.Label).SetText(title)
			box.Objects[1].(*widget.Label).SetText(sub)
		},
	)
	s.mountList.OnSelected = func(id widget.ListItemID) {
		s.selected = id
		s.updateProgress()
	}
	s.mountList.OnUnselected = func(widget.ListItemID) {
		s.selected = -1
		s.updateProgress()
	}

	s.progress = widget.NewProgressBar()
	s.progressBusy = widget.NewProgressBarInfinite()
	s.progressBusy.Hide()
	s.progressLabel = widget.NewLabel("Choose a folder to see its progress.")
	s.progressLabel.Truncation = fyne.TextTruncateEllipsis

	s.pauseButton = widget.NewButton("Pause syncing", s.togglePause)
	actions := container.NewHBox(
		widget.NewButton("Sync now", s.syncNow),
		s.pauseButton,
		widget.NewButton("Show problems", s.showIssues),
		widget.NewButton("Free up space", s.freeUpSpace),
		widget.NewButton("Resync", s.resyncMount),
		widget.NewButton("Remove", s.removeMount),
	)

	s.spaceSelect = widget.NewSelect(nil, nil)
	s.spaceSelect.PlaceHolder = "Choose a space"
	s.modeSelect = widget.NewSelect([]string{modeSyncLabel, modeVirtualLabel}, nil)
	s.modeSelect.SetSelectedIndex(0)
	s.localPath = widget.NewEntry()
	s.prefix = widget.NewEntry()
	s.prefix.SetPlaceHolder("Leave empty for the whole space")
	add := widget.NewButton("Add folder", s.addMount)
	add.Importance = widget.HighImportance

	form := widget.NewForm(
		widget.NewFormItem("Space", s.spaceSelect),
		widget.NewFormItem("How to store it", s.modeSelect),
		widget.NewFormItem("Local folder", container.NewBorder(nil, nil, nil,
			widget.NewButton("Browse…", func() { s.browseLocal(s.localPath) }), s.localPath)),
		widget.NewFormItem("Server subfolder", container.NewBorder(nil, nil, nil,
			widget.NewButton("Browse…", s.browseRemote), s.prefix)),
	)

	top := container.NewVBox(heading("Synced folders"))
	bottom := container.NewVBox(
		s.progressLabel,
		container.NewStack(s.progress, s.progressBusy),
		actions,
		widget.NewSeparator(),
		heading("Add a folder"),
		form,
		container.NewHBox(add),
	)
	return container.NewBorder(top, bottom, nil, nil, s.mountList)
}

func (s *settingsApp) activityPage() fyne.CanvasObject {
	s.debug = widget.NewCheck("Verbose console logging (the activity log is always detailed)", s.setDebugLogging)
	s.autoscroll = widget.NewCheck("Follow", nil)
	s.autoscroll.SetChecked(true)
	s.logs = widget.NewTextGrid()
	s.logScroll = container.NewScroll(s.logs)
	s.logPath = widget.NewLabel("")
	s.logPath.Truncation = fyne.TextTruncateEllipsis
	top := container.NewVBox(
		s.debug,
		container.NewHBox(widget.NewButton("Refresh", s.refreshLogs), s.autoscroll, layout.NewSpacer()),
	)
	return container.NewBorder(top, s.logPath, nil, nil, s.logScroll)
}

// --- talking to the daemon --------------------------------------------------

// background runs f off the UI goroutine and hands its error back on it.
func (s *settingsApp) background(f func(context.Context) error, done func(error)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := f(ctx)
		cancel()
		fyne.Do(func() { done(err) })
	}()
}

func (s *settingsApp) showError(err error) {
	if err != nil {
		dialog.ShowError(err, s.w)
	}
}

func (s *settingsApp) refresh() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		st, err := s.client.Status(ctx)
		if err != nil {
			fyne.Do(func() { s.showError(err) })
			return
		}
		var spaces []ui.SpaceView
		var spaceErr error
		if st.SignedIn {
			spaces, spaceErr = s.client.Spaces(ctx)
		}
		logs, logErr := s.client.Logs(ctx, 300)
		fyne.Do(func() {
			s.applyStatus(st, spaces)
			if logErr == nil {
				s.applyLogs(logs)
			}
			s.showError(spaceErr)
		})
	}()
}

func (s *settingsApp) poll() {
	if s.polling {
		return
	}
	s.polling = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		st, err := s.client.Status(ctx)
		cancel()
		fyne.Do(func() {
			s.polling = false
			if err != nil {
				return
			}
			if st.SignedIn != s.last.SignedIn || st.SigningIn != s.last.SigningIn {
				s.refresh()
				return
			}
			s.last = st
			s.applyPaused(st)
			s.applyMounts(st.Mounts)
		})
	}()
}

func (s *settingsApp) applyStatus(st ui.StatusReport, spaces []ui.SpaceView) {
	s.last = st
	// Showing and hiding a box does not lay its parent out again.
	defer s.accountBox.Refresh()
	if !st.SignedIn {
		s.status.SetText("Not connected.")
		s.signedInBox.Hide()
		s.signInBox.Show()
		s.setupShown = false
		if st.SigningIn {
			s.waitingBox.Show()
			s.signInButton.Disable()
		} else {
			s.waitingBox.Hide()
			s.signInButton.Enable()
		}
		if st.SignInURL != "" {
			s.signInURL = st.SignInURL
		}
		if st.SignInError != "" && st.SignInError != s.shownErr {
			s.shownErr = st.SignInError
			s.showError(errors.New(st.SignInError))
		}
		return
	}

	s.status.SetText("Syncing with your server.")
	s.signInBox.Hide()
	s.signedInBox.Show()
	s.account.SetText(st.Account)
	s.server.SetText(st.ServerURL)
	s.settingDebug = true
	s.debug.SetChecked(st.DebugLogging)
	s.settingDebug = false

	s.localPath.SetPlaceHolder(filepath.Join(st.DefaultFolder, "Photos"))
	if st.VirtualSupported {
		s.modeSelect.Enable()
	} else {
		s.modeSelect.SetSelectedIndex(0)
		s.modeSelect.Disable()
	}

	s.spaceViews = spaces
	names := make([]string, len(spaces))
	for i, sp := range spaces {
		names[i] = sp.Name + " (" + sp.Role + ")"
	}
	keep := s.spaceSelect.SelectedIndex()
	s.spaceSelect.SetOptions(names)
	if keep >= 0 && keep < len(names) {
		s.spaceSelect.SetSelectedIndex(keep)
	} else if len(names) > 0 {
		s.spaceSelect.SetSelectedIndex(0)
	}

	s.applyPaused(st)
	s.applyMounts(st.Mounts)
	if st.LastError != "" && st.LastError != s.lastErr {
		s.lastErr = st.LastError
		s.showError(errors.New(st.LastError))
	}
	if !s.setupShown && len(st.Mounts) == 0 && len(spaces) > 0 {
		s.setupShown = true
		s.setupDialog(st, spaces)
	}
}

func (s *settingsApp) applyPaused(st ui.StatusReport) {
	if st.Paused {
		s.pauseButton.SetText("Resume syncing")
		s.pauseButton.Importance = widget.HighImportance
	} else {
		s.pauseButton.SetText("Pause syncing")
		s.pauseButton.Importance = widget.MediumImportance
	}
	s.pauseButton.Refresh()
}

func mountStateText(m ui.MountView) string {
	if m.Detail != "" {
		return m.State + " — " + m.Detail
	}
	return m.State
}

func (s *settingsApp) applyMounts(mounts []ui.MountView) {
	selectedID := ""
	if s.selected >= 0 && s.selected < len(s.mountViews) {
		selectedID = s.mountViews[s.selected].ID
	}
	s.mountViews = mounts
	s.mountList.Refresh()
	sel := -1
	for i, m := range mounts {
		if m.ID == selectedID {
			sel = i
		}
	}
	if sel < 0 && len(mounts) > 0 {
		sel = 0
	}
	if sel != s.selected && sel >= 0 {
		s.mountList.Select(sel) // calls OnSelected, which updates progress
		return
	}
	s.selected = sel
	s.updateProgress()
}

func (s *settingsApp) updateProgress() {
	if s.selected < 0 || s.selected >= len(s.mountViews) {
		s.progressLabel.SetText("Choose a folder to see its progress.")
		s.progressBusy.Hide()
		s.progressBusy.Stop()
		s.progress.Show()
		s.progress.SetValue(0)
		return
	}
	m := s.mountViews[s.selected]
	active := m.State == "walking" || m.State == "syncing" || m.State == "starting"
	if active && m.Total == 0 {
		s.progress.Hide()
		s.progressBusy.Show()
		s.progressBusy.Start()
	} else {
		s.progressBusy.Hide()
		s.progressBusy.Stop()
		s.progress.Show()
		max := float64(m.Total)
		if max < 1 {
			max = 1
		}
		s.progress.Max = max
		s.progress.SetValue(float64(m.Completed))
	}
	label := m.Detail
	if label == "" {
		if m.State == "idle" {
			label = "Up to date"
		} else {
			label = m.State
		}
	}
	if m.Current != "" {
		label += " — " + m.Current
	}
	s.progressLabel.SetText(label)
}

func (s *settingsApp) applyLogs(v ui.LogView) {
	s.logs.SetText(strings.Join(v.Lines, "\n"))
	s.logPath.SetText("Full log: " + v.Path)
	if s.autoscroll.Checked {
		s.logScroll.ScrollToBottom()
	}
}

func (s *settingsApp) refreshLogs() {
	s.background(func(ctx context.Context) error {
		v, err := s.client.Logs(ctx, 300)
		if err == nil {
			fyne.Do(func() { s.applyLogs(v) })
		}
		return err
	}, s.showError)
}

// --- account ----------------------------------------------------------------

func (s *settingsApp) signInWithBrowser() {
	server := s.serverInput.Text
	s.shownErr = ""
	s.background(func(ctx context.Context) error {
		u, err := s.client.SignInWithBrowser(ctx, server)
		if err == nil {
			fyne.Do(func() { s.signInURL = u })
		}
		return err
	}, func(err error) {
		s.showError(err)
		s.refresh()
	})
}

func (s *settingsApp) reopenSignIn() {
	if s.signInURL != "" {
		s.showError(openURL(context.Background(), s.signInURL))
	}
}

func (s *settingsApp) cancelSignIn() {
	s.background(s.client.CancelSignIn, func(err error) {
		s.showError(err)
		s.refresh()
	})
}

func (s *settingsApp) signInWithToken() {
	server, token := s.serverInput.Text, s.tokenInput.Text
	s.background(func(ctx context.Context) error { return s.client.SignIn(ctx, server, token) }, func(err error) {
		s.tokenInput.SetText("")
		s.showError(err)
		s.refresh()
	})
}

func (s *settingsApp) signOut() {
	dialog.ShowConfirm("Sign out", "Sign out and stop syncing? Downloaded files stay on this computer.", func(ok bool) {
		if !ok {
			return
		}
		s.background(s.client.SignOut, func(err error) {
			s.showError(err)
			s.refresh()
		})
	}, s.w)
}

// --- folders ----------------------------------------------------------------

// browseLocal fills target with a folder the user picks. The operating
// system's own dialog comes first (pickLocalFolder: Explorer's on Windows,
// the desktop's through zenity or kdialog on Linux) because that is the one
// with the user's bookmarks and drives in it; Fyne's own dialog is the
// fallback when none is installed.
func (s *settingsApp) browseLocal(target *widget.Entry) {
	go func() {
		path, err := pickLocalFolder(context.Background())
		fyne.Do(func() {
			switch {
			case err == nil && path != "":
				target.SetText(path)
			case err == nil: // cancelled
			default:
				s.fyneFolderDialog(target)
			}
		})
	}()
}

func (s *settingsApp) fyneFolderDialog(target *widget.Entry) {
	d := dialog.NewFolderOpen(func(uri fyne.ListableURI, err error) {
		if err != nil {
			s.showError(err)
			return
		}
		if uri != nil {
			target.SetText(uri.Path())
		}
	}, s.w)
	d.Resize(fyne.NewSize(760, 520))
	d.Show()
}

func (s *settingsApp) selectedSpace() (ui.SpaceView, bool) {
	i := s.spaceSelect.SelectedIndex()
	if i < 0 || i >= len(s.spaceViews) {
		return ui.SpaceView{}, false
	}
	return s.spaceViews[i], true
}

// browseRemote is a lazy server-folder picker: one request per folder opened,
// never the whole tree. A typed subfolder that does not exist on the server
// would leave the mount retrying a 404 forever, so picking beats typing.
func (s *settingsApp) browseRemote() {
	sp, ok := s.selectedSpace()
	if !ok {
		s.showError(errors.New("choose a space first"))
		return
	}
	current := strings.Trim(s.prefix.Text, "/")
	var folders []ui.FolderView
	pathLabel := widget.NewLabel("")
	list := widget.NewList(
		func() int { return len(folders) },
		func() fyne.CanvasObject { return widget.NewLabel("") },
		func(id widget.ListItemID, o fyne.CanvasObject) {
			if id < len(folders) {
				o.(*widget.Label).SetText(folders[id].Name + "/")
			}
		},
	)
	var load func(string)
	load = func(p string) {
		s.background(func(ctx context.Context) error {
			fs, err := s.client.ListFolders(ctx, sp.ID, p)
			if err == nil {
				fyne.Do(func() {
					current, folders = p, fs
					pathLabel.SetText(sp.Name + " / " + current)
					list.UnselectAll()
					list.Refresh()
				})
			}
			return err
		}, s.showError)
	}
	list.OnSelected = func(id widget.ListItemID) {
		if id < len(folders) {
			load(folders[id].Path)
		}
	}

	var d *dialog.CustomDialog
	up := widget.NewButton("Up", func() {
		if current == "" {
			return
		}
		parent := pathpkg.Dir(current)
		if parent == "." {
			parent = ""
		}
		load(parent)
	})
	use := widget.NewButton("Use this folder", func() {
		s.prefix.SetText(current)
		d.Hide()
	})
	use.Importance = widget.HighImportance
	content := container.NewBorder(pathLabel,
		container.NewHBox(up, layout.NewSpacer(), widget.NewButton("Cancel", func() { d.Hide() }), use),
		nil, nil, list)
	d = dialog.NewCustomWithoutButtons("Choose a server folder", content, s.w)
	d.Resize(fyne.NewSize(520, 440))
	d.Show()
	load(current)
}

func (s *settingsApp) addMount() {
	sp, ok := s.selectedSpace()
	if !ok {
		s.showError(errors.New("choose a space"))
		return
	}
	mode := "sync"
	if s.modeSelect.SelectedIndex() == 1 {
		mode = "virtual"
	}
	local := s.localPath.Text
	if local == "" {
		local = filepath.Join(s.last.DefaultFolder, safeFolderName(sp.Name))
	}
	req := ui.MountRequest{SpaceID: sp.ID, Prefix: strings.Trim(s.prefix.Text, "/"), LocalPath: local, Mode: mode}
	s.background(func(ctx context.Context) error { return s.client.AddMount(ctx, req) }, func(err error) {
		if err != nil {
			s.showError(err)
			return
		}
		s.localPath.SetText("")
		s.prefix.SetText("")
		s.refresh()
	})
}

func (s *settingsApp) selectedMount() (ui.MountView, bool) {
	if s.selected < 0 || s.selected >= len(s.mountViews) {
		s.showError(errors.New("choose a synced folder"))
		return ui.MountView{}, false
	}
	return s.mountViews[s.selected], true
}

func (s *settingsApp) removeMount() {
	m, ok := s.selectedMount()
	if !ok {
		return
	}
	dialog.ShowConfirm("Remove folder", "Stop syncing "+m.LocalPath+"? Downloaded files stay where they are.", func(yes bool) {
		if yes {
			s.background(func(ctx context.Context) error { return s.client.RemoveMount(ctx, m.ID) }, func(err error) {
				s.showError(err)
				s.refresh()
			})
		}
	}, s.w)
}

func (s *settingsApp) freeUpSpace() {
	m, ok := s.selectedMount()
	if !ok {
		return
	}
	if !m.CanFreeUpSpace {
		s.showError(errors.New("only online-only folders can free up space"))
		return
	}
	s.background(func(ctx context.Context) error { return s.client.FreeUpSpace(ctx, m.ID) }, s.showError)
}

// showIssues lists the selected folder's problems: files kept twice, and
// server changes skipped because they could not be applied here.
func (s *settingsApp) showIssues() {
	m, ok := s.selectedMount()
	if !ok {
		return
	}
	if len(m.Issues) == 0 {
		dialog.ShowInformation("FileYard Sync", "Nothing needs your attention in this folder.", s.w)
		return
	}
	var b strings.Builder
	for i, is := range m.Issues {
		if i == 10 {
			fmt.Fprintf(&b, "…and %d more in the activity log.\n", len(m.Issues)-10)
			break
		}
		label := "Not applied"
		if is.Kind == "conflict" {
			label = "Kept both copies"
		}
		fmt.Fprintf(&b, "%s (%s)\n%s\n\n", label, is.Time.Local().Format("2006-01-02 15:04"), is.Message)
	}
	text := wrapped(b.String())
	scroll := container.NewVScroll(text)
	scroll.SetMinSize(fyne.NewSize(560, 300))
	dialog.ShowCustomConfirm("Needs your attention", "Clear this list", "Close", scroll, func(clear bool) {
		if clear {
			s.background(func(ctx context.Context) error { return s.client.DismissIssues(ctx, m.ID) }, func(err error) {
				s.showError(err)
				s.refresh()
			})
		}
	}, s.w)
}

func (s *settingsApp) resyncMount() {
	m, ok := s.selectedMount()
	if !ok {
		return
	}
	dialog.ShowConfirm("Resync folder", "Rebuild this folder from the server? Local files are kept; one that differs from the server is kept twice.", func(yes bool) {
		if yes {
			s.background(func(ctx context.Context) error { return s.client.ResyncMount(ctx, m.ID) }, func(err error) {
				s.showError(err)
				s.refresh()
			})
		}
	}, s.w)
}

func (s *settingsApp) syncNow() {
	s.background(s.client.SyncNow, s.showError)
}

func (s *settingsApp) togglePause() {
	want := !s.last.Paused
	s.background(func(ctx context.Context) error { return s.client.SetPaused(ctx, want) }, func(err error) {
		s.showError(err)
		s.poll()
	})
}

func (s *settingsApp) setDebugLogging(enabled bool) {
	if s.settingDebug {
		return
	}
	s.background(func(ctx context.Context) error { return s.client.SetDebugLogging(ctx, enabled) }, s.showError)
}

// --- first run --------------------------------------------------------------

// setupDialog is the first-run choice offered right after signing in: which
// spaces to keep on this computer, where, and whether to download everything
// or keep files online only. Each chosen space becomes an ordinary mount, so
// everything here can be changed later on the Folders tab.
func (s *settingsApp) setupDialog(st ui.StatusReport, spaces []ui.SpaceView) {
	checks := make([]*widget.Check, len(spaces))
	paths := make([]*widget.Entry, len(spaces))
	rows := container.NewVBox()
	for i, sp := range spaces {
		checks[i] = widget.NewCheck(sp.Name, nil)
		checks[i].SetChecked(true)
		paths[i] = widget.NewEntry()
		paths[i].SetText(filepath.Join(st.DefaultFolder, safeFolderName(sp.Name)))
		entry := paths[i]
		rows.Add(checks[i])
		rows.Add(container.NewBorder(nil, nil, nil,
			widget.NewButton("Browse…", func() { s.browseLocal(entry) }), entry))
	}
	scroll := container.NewVScroll(rows)
	scroll.SetMinSize(fyne.NewSize(600, 240))

	virtualText := "Online only — every file is listed, but downloaded only when you open it"
	if !st.VirtualSupported {
		virtualText = "Online only — not available on this computer yet"
	}
	syncText := "Download everything — real files, available offline"
	options := []string{syncText, virtualText}
	if !st.VirtualSupported {
		options = options[:1]
	}
	mode := widget.NewRadioGroup(options, nil)
	mode.Required = true
	mode.SetSelected(syncText)
	modeBox := container.NewVBox(mode)
	if !st.VirtualSupported {
		modeBox.Add(wrapped("Online only (files downloaded when you open them) is not available on this computer yet."))
	}

	var d *dialog.CustomDialog
	start := widget.NewButton("Start syncing", func() {
		m := "sync"
		if mode.Selected == virtualText {
			m = "virtual"
		}
		var errs []error
		chosen := 0
		for i, sp := range spaces {
			if !checks[i].Checked {
				continue
			}
			chosen++
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			err := s.client.AddMount(ctx, ui.MountRequest{SpaceID: sp.ID, LocalPath: paths[i].Text, Mode: m})
			cancel()
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", sp.Name, err))
				continue
			}
			// Added: unticked, so correcting a refused path and clicking
			// again does not add this one twice.
			checks[i].SetChecked(false)
		}
		if chosen == 0 {
			s.showError(errors.New("choose at least one space, or click Not now"))
			return
		}
		if len(errs) > 0 {
			s.showError(errors.Join(errs...))
			return
		}
		d.Hide()
		s.refresh()
	})
	start.Importance = widget.HighImportance

	content := container.NewVBox(
		wrapped("Pick the spaces to keep on this computer, and where. You can change this later on the Folders tab."),
		scroll,
		heading("How to keep them"),
		modeBox,
		container.NewHBox(layout.NewSpacer(), widget.NewButton("Not now", func() { d.Hide() }), start),
	)
	d = dialog.NewCustomWithoutButtons("Choose what to sync", content, s.w)
	d.Show()
}
