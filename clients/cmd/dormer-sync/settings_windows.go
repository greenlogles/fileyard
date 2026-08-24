//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	pathpkg "path"
	"strings"
	"time"

	"github.com/greenlogles/dormer/clients/ui"
	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
)

// openSettings runs the settings UI separately so closing it never stops the
// tray icon or an in-progress sync.
func openSettings(_ context.Context, dir, _, _ string) error {
	cmd := exec.Command(os.Args[0], "--desktop-ui", "--config", dir)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start desktop settings: %w", err)
	}
	return cmd.Process.Release()
}

func runDesktopUI(dir string) error {
	client, err := ui.DialConfig(dir)
	if err != nil {
		return fmt.Errorf("find running sync client: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	alive := client.Alive(ctx)
	cancel()
	if !alive {
		return fmt.Errorf("the sync client is not running")
	}

	return newNativeSettings(client).run()
}

// nativeSettings uses Win32 controls through Walk. It speaks only to the
// loopback control API already used by the tray; it contains no browser engine
// or WebView runtime dependency.
type nativeSettings struct {
	client                                                             *ui.LocalClient
	mw                                                                 *walk.MainWindow
	status, account, server, logPath                                   *walk.Label
	signIn, signedIn                                                   *walk.Composite
	serverInput, emailInput, passwordInput, tokenInput, twoFactorInput *walk.LineEdit
	twoFactorButton                                                    *walk.PushButton
	twoFactorHint                                                      *walk.Label
	mounts                                                             *walk.ListBox
	spaces, mode                                                       *walk.ComboBox
	localPath, prefix                                                  *walk.LineEdit
	debug                                                              *walk.CheckBox
	autoscroll                                                         *walk.CheckBox
	autostart                                                          *walk.CheckBox
	logs                                                               *walk.TextEdit
	progress                                                           *walk.ProgressBar
	progressLabel                                                      *walk.Label
	spaceViews                                                         []ui.SpaceView
	mountViews                                                         []ui.MountView
	settingDebug, settingAutostart, pollingStatus                      bool
}

func newNativeSettings(c *ui.LocalClient) *nativeSettings { return &nativeSettings{client: c} }

func (n *nativeSettings) run() error {
	err := (MainWindow{AssignTo: &n.mw, Title: "Dormer Sync", MinSize: Size{860, 620}, Size: Size{980, 760}, Layout: VBox{}, Children: []Widget{
		TabWidget{Pages: []TabPage{
			{Title: "Account", Layout: VBox{}, Children: n.accountPage()},
			{Title: "Folders", Layout: VBox{}, Children: n.foldersPage()},
			{Title: "Activity", Layout: VBox{}, Children: n.activityPage()},
		}},
	}}).Create()
	if err != nil {
		return fmt.Errorf("create native settings window: %w", err)
	}
	n.refresh()
	stopPolling := make(chan struct{})
	n.mw.Disposing().Attach(func() { close(stopPolling) })
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if n.mw.IsDisposed() {
					return
				}
				n.mw.Synchronize(n.pollStatus)
			case <-stopPolling:
				return
			}
		}
	}()
	n.mw.Run()
	return nil
}

func (n *nativeSettings) accountPage() []Widget {
	return []Widget{
		Label{AssignTo: &n.status, Text: "Connecting to Dormer Sync…"},
		Composite{AssignTo: &n.signIn, Layout: VBox{}, Children: []Widget{
			Label{Text: "Connect this computer to your Dormer server."},
			Composite{Layout: Grid{Columns: 2}, Children: []Widget{
				Label{Text: "Server address:"}, LineEdit{AssignTo: &n.serverInput},
				Label{Text: "Email:"}, LineEdit{AssignTo: &n.emailInput},
				Label{Text: "Password:"}, LineEdit{AssignTo: &n.passwordInput, PasswordMode: true},
			}},
			PushButton{Text: "Sign in", OnClicked: n.signInWithPassword},
			Label{Text: "Your password is exchanged immediately for a device token and is never stored."},
			Composite{Layout: Grid{Columns: 2}, Children: []Widget{Label{Text: "App token:"}, LineEdit{AssignTo: &n.tokenInput, PasswordMode: true}}},
			PushButton{Text: "Connect with app token", OnClicked: n.signInWithToken},
			Label{AssignTo: &n.twoFactorHint, Visible: false},
			Composite{Layout: HBox{}, Children: []Widget{LineEdit{AssignTo: &n.twoFactorInput, Visible: false}, PushButton{AssignTo: &n.twoFactorButton, Text: "Verify code", Visible: false, OnClicked: n.verifyTwoFactor}}},
		}},
		Composite{AssignTo: &n.signedIn, Layout: VBox{}, Visible: false, Children: []Widget{
			Label{AssignTo: &n.account}, Label{AssignTo: &n.server},
			PushButton{Text: "Sign out", OnClicked: n.signOut},
			Label{Text: "Signing out stops syncing. Local files remain on this computer."},
			CheckBox{AssignTo: &n.autostart, Text: "Start Dormer Sync when I sign in to Windows", OnCheckedChanged: n.setAutostart},
		}},
	}
}

func (n *nativeSettings) foldersPage() []Widget {
	return []Widget{
		Label{Text: "Synced folders"}, ListBox{AssignTo: &n.mounts, OnCurrentIndexChanged: n.updateProgress},
		Label{AssignTo: &n.progressLabel, Text: "Choose a folder to see its progress."},
		ProgressBar{AssignTo: &n.progress, MinValue: 0, MaxValue: 1},
		Composite{Layout: HBox{}, Children: []Widget{PushButton{Text: "Remove selected", OnClicked: n.removeMount}, PushButton{Text: "Free up space", OnClicked: n.freeUpSpace}, PushButton{Text: "Sync now", OnClicked: n.syncNow}, PushButton{Text: "Refresh", OnClicked: n.refresh}}},
		Label{Text: "Add a folder"},
		Composite{Layout: Grid{Columns: 2}, Children: []Widget{
			Label{Text: "Space:"}, ComboBox{AssignTo: &n.spaces},
			Label{Text: "Storage:"}, ComboBox{AssignTo: &n.mode, Model: []string{"Always available (sync)", "Online only (virtual)"}},
			Label{Text: "Local folder:"}, Composite{Layout: HBox{}, Children: []Widget{LineEdit{AssignTo: &n.localPath}, PushButton{Text: "Browse…", OnClicked: n.pickLocalFolder}}},
			Label{Text: "Server subfolder:"}, Composite{Layout: HBox{}, Children: []Widget{LineEdit{AssignTo: &n.prefix}, PushButton{Text: "Browse…", OnClicked: n.pickRemoteFolder}}},
		}}, PushButton{Text: "Add folder", OnClicked: n.addMount},
	}
}

func (n *nativeSettings) activityPage() []Widget {
	return []Widget{
		CheckBox{AssignTo: &n.debug, Text: "Verbose console logging (activity log is always detailed)", OnCheckedChanged: n.setDebugLogging},
		Composite{Layout: HBox{}, Children: []Widget{
			PushButton{Text: "Refresh activity", OnClicked: n.refreshLogs},
			CheckBox{AssignTo: &n.autoscroll, Text: "Auto-scroll", Checked: true},
		}},
		TextEdit{AssignTo: &n.logs, ReadOnly: true, VScroll: true}, Label{AssignTo: &n.logPath},
	}
}

func (n *nativeSettings) withClient(f func(context.Context) error, done func(error)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := f(ctx)
		cancel()
		n.mw.Synchronize(func() { done(err) })
	}()
}

func (n *nativeSettings) refresh() {
	n.withClient(func(ctx context.Context) error {
		st, err := n.client.Status(ctx)
		if err != nil {
			return err
		}
		var spaces []ui.SpaceView
		var spaceErr error
		if st.SignedIn {
			spaces, spaceErr = n.client.Spaces(ctx)
		}
		autostart, autostartErr := n.client.Autostart(ctx)
		logs, logErr := n.client.Logs(ctx, 200)
		n.mw.Synchronize(func() {
			n.applyStatus(st, spaces)
			if autostartErr == nil {
				n.applyAutostart(autostart)
			}
			if logErr == nil {
				n.applyLogs(logs)
			}
		})
		return spaceErr
	}, n.showError)
}

func (n *nativeSettings) pollStatus() {
	if n.pollingStatus {
		return
	}
	n.pollingStatus = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		st, err := n.client.Status(ctx)
		cancel()
		if n.mw.IsDisposed() {
			return
		}
		n.mw.Synchronize(func() {
			n.pollingStatus = false
			if err == nil {
				n.applyMounts(st.Mounts)
			}
		})
	}()
}

func (n *nativeSettings) applyStatus(st ui.StatusReport, spaces []ui.SpaceView) {
	n.signIn.SetVisible(!st.SignedIn)
	n.signedIn.SetVisible(st.SignedIn)
	if !st.SignedIn {
		n.status.SetText("Connect this computer to your Dormer server.")
		return
	}
	n.status.SetText("Syncing with your server.")
	n.account.SetText(st.Account)
	n.server.SetText(st.ServerURL)
	n.settingDebug = true
	n.debug.SetChecked(st.DebugLogging)
	n.settingDebug = false
	n.applyMounts(st.Mounts)
	n.spaceViews = spaces
	names := make([]string, len(spaces))
	for i, s := range spaces {
		names[i] = s.Name + " (" + s.Role + ")"
	}
	n.spaces.SetModel(names)
	if len(names) > 0 && n.spaces.CurrentIndex() < 0 {
		n.spaces.SetCurrentIndex(0)
	}
	if n.mode.CurrentIndex() < 0 {
		n.mode.SetCurrentIndex(0)
	}
	if st.LastError != "" {
		n.showError(fmt.Errorf("%s", st.LastError))
	}
}

func (n *nativeSettings) applyMounts(mounts []ui.MountView) {
	selectedID := ""
	if i := n.mounts.CurrentIndex(); i >= 0 && i < len(n.mountViews) {
		selectedID = n.mountViews[i].ID
	}
	n.mountViews = mounts
	items := make([]string, len(mounts))
	selected := -1
	for i, m := range mounts {
		prefix := m.Prefix
		if prefix != "" {
			prefix = " / " + prefix
		}
		detail := m.Detail
		if detail != "" {
			detail = " — " + detail
		}
		items[i] = m.SpaceName + prefix + " — " + m.LocalPath + " — " + m.State + detail
		if m.ID == selectedID {
			selected = i
		}
	}
	n.mounts.SetModel(items)
	if selected < 0 && len(items) > 0 {
		selected = 0
	}
	if selected >= 0 {
		n.mounts.SetCurrentIndex(selected)
	}
	n.updateProgress()
}

func (n *nativeSettings) updateProgress() {
	i := n.mounts.CurrentIndex()
	if i < 0 || i >= len(n.mountViews) {
		n.progressLabel.SetText("Choose a folder to see its progress.")
		n.progress.SetMarqueeMode(false)
		n.progress.SetRange(0, 1)
		n.progress.SetValue(0)
		return
	}
	m := n.mountViews[i]
	active := m.State == "walking" || m.State == "syncing" || m.State == "starting"
	if active && m.Total == 0 {
		n.progress.SetMarqueeMode(true)
	} else {
		n.progress.SetMarqueeMode(false)
		max := m.Total
		if max < 1 {
			max = 1
		}
		n.progress.SetRange(0, max)
		n.progress.SetValue(m.Completed)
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
	n.progressLabel.SetText(label)
}

func (n *nativeSettings) applyLogs(v ui.LogView) {
	n.logs.SetText(strings.Join(v.Lines, "\r\n"))
	n.logPath.SetText("Full log: " + v.Path)
	if n.autoscroll.Checked() {
		end := n.logs.TextLength()
		n.logs.SetTextSelection(end, end)
		n.logs.ScrollToCaret()
	}
}
func (n *nativeSettings) refreshLogs() {
	n.withClient(func(ctx context.Context) error {
		v, err := n.client.Logs(ctx, 200)
		if err == nil {
			n.mw.Synchronize(func() { n.applyLogs(v) })
		}
		return err
	}, n.showError)
}

func (n *nativeSettings) signInWithPassword() {
	server, email, password := n.serverInput.Text(), n.emailInput.Text(), n.passwordInput.Text()
	n.withClient(func(ctx context.Context) error {
		prompt, err := n.client.SignInWithPassword(ctx, server, email, password)
		n.mw.Synchronize(func() { n.passwordInput.SetText("") })
		if err != nil || prompt == nil {
			return err
		}
		n.mw.Synchronize(func() {
			hint := "Enter the code from your authenticator app."
			if prompt.SentTo != "" {
				hint = "Enter the code sent to " + prompt.SentTo + "."
			}
			n.twoFactorHint.SetText(hint)
			n.twoFactorHint.SetVisible(true)
			n.twoFactorInput.SetVisible(true)
			n.twoFactorButton.SetVisible(true)
		})
		return nil
	}, func(err error) {
		if err != nil {
			n.showError(err)
		} else {
			n.refresh()
		}
	})
}
func (n *nativeSettings) signInWithToken() {
	server, token := n.serverInput.Text(), n.tokenInput.Text()
	n.withClient(func(ctx context.Context) error { return n.client.SignIn(ctx, server, token) }, func(err error) {
		n.tokenInput.SetText("")
		if err != nil {
			n.showError(err)
		} else {
			n.refresh()
		}
	})
}
func (n *nativeSettings) verifyTwoFactor() {
	code := n.twoFactorInput.Text()
	n.withClient(func(ctx context.Context) error { return n.client.VerifyTwoFactor(ctx, code) }, func(err error) {
		if err != nil {
			n.showError(err)
			return
		}
		n.twoFactorInput.SetText("")
		n.twoFactorInput.SetVisible(false)
		n.twoFactorButton.SetVisible(false)
		n.twoFactorHint.SetVisible(false)
		n.refresh()
	})
}
func (n *nativeSettings) signOut() {
	if walk.MsgBox(n.mw, "Sign out", "Sign out and stop syncing? Local files will remain on this computer.", walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != 6 {
		return
	}
	n.withClient(func(ctx context.Context) error { return n.client.SignOut(ctx) }, func(err error) {
		if err != nil {
			n.showError(err)
		} else {
			n.refresh()
		}
	})
}

func (n *nativeSettings) pickLocalFolder() {
	dlg := walk.FileDialog{Title: "Choose a folder to sync", InitialDirPath: n.localPath.Text()}
	if ok, err := dlg.ShowBrowseFolder(n.mw); err != nil {
		n.showError(err)
	} else if ok {
		n.localPath.SetText(dlg.FilePath)
	}
}
func (n *nativeSettings) pickRemoteFolder() {
	i := n.spaces.CurrentIndex()
	if i < 0 || i >= len(n.spaceViews) {
		n.showError(fmt.Errorf("choose a space first"))
		return
	}
	selected, ok, err := n.remoteFolderDialog(n.spaceViews[i].ID, n.prefix.Text())
	if err != nil {
		n.showError(err)
	} else if ok {
		n.prefix.SetText(selected)
	}
}

// remoteFolderDialog is a native, lazy directory picker: it makes one request
// per expanded directory, rather than attempting to download an entire tree.
func (n *nativeSettings) remoteFolderDialog(spaceID, initial string) (selected string, accepted bool, err error) {
	var dlg *walk.Dialog
	var pathLabel *walk.Label
	var list *walk.ListBox
	var folders []ui.FolderView
	current := strings.Trim(initial, "/")
	load := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var e error
		folders, e = n.client.ListFolders(ctx, spaceID, current)
		if e != nil {
			return e
		}
		items := make([]string, len(folders))
		for i, f := range folders {
			items[i] = f.Name
		}
		pathLabel.SetText("Server folder: /" + current)
		return list.SetModel(items)
	}
	err = (Dialog{AssignTo: &dlg, Title: "Choose server subfolder", MinSize: Size{500, 400}, Layout: VBox{}, Children: []Widget{
		Label{AssignTo: &pathLabel}, ListBox{AssignTo: &list, OnItemActivated: func() {
			i := list.CurrentIndex()
			if i >= 0 && i < len(folders) {
				current = folders[i].Path
				if e := load(); e != nil {
					n.showError(e)
				}
			}
		}},
		Composite{Layout: HBox{}, Children: []Widget{
			PushButton{Text: "Up", OnClicked: func() {
				if current != "" {
					current = pathpkg.Dir(current)
					if current == "." {
						current = ""
					}
					if e := load(); e != nil {
						n.showError(e)
					}
				}
			}},
			PushButton{Text: "Use this folder", OnClicked: func() { selected = current; accepted = true; dlg.Accept() }}, PushButton{Text: "Cancel", OnClicked: func() { dlg.Cancel() }},
		}},
	}}).Create(n.mw)
	if err != nil {
		return "", false, err
	}
	if err = load(); err != nil {
		dlg.Dispose()
		return "", false, err
	}
	dlg.Run()
	return selected, accepted, nil
}

func (n *nativeSettings) addMount() {
	i := n.spaces.CurrentIndex()
	if i < 0 || i >= len(n.spaceViews) {
		n.showError(fmt.Errorf("choose a space"))
		return
	}
	mode := "sync"
	if n.mode.CurrentIndex() == 1 {
		mode = "virtual"
	}
	req := ui.MountRequest{SpaceID: n.spaceViews[i].ID, Prefix: strings.Trim(n.prefix.Text(), "/"), LocalPath: n.localPath.Text(), Mode: mode}
	n.withClient(func(ctx context.Context) error { return n.client.AddMount(ctx, req) }, func(err error) {
		if err != nil {
			n.showError(err)
			return
		}
		n.localPath.SetText("")
		n.prefix.SetText("")
		n.refresh()
	})
}
func (n *nativeSettings) selectedMount() (ui.MountView, bool) {
	i := n.mounts.CurrentIndex()
	if i < 0 || i >= len(n.mountViews) {
		return ui.MountView{}, false
	}
	return n.mountViews[i], true
}
func (n *nativeSettings) removeMount() {
	m, ok := n.selectedMount()
	if !ok {
		n.showError(fmt.Errorf("choose a synced folder"))
		return
	}
	if walk.MsgBox(n.mw, "Remove folder", "Stop syncing this folder? Local files will be left alone.", walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != 6 {
		return
	}
	n.withClient(func(ctx context.Context) error { return n.client.RemoveMount(ctx, m.ID) }, func(err error) {
		if err != nil {
			n.showError(err)
		} else {
			n.refresh()
		}
	})
}
func (n *nativeSettings) freeUpSpace() {
	m, ok := n.selectedMount()
	if !ok {
		n.showError(fmt.Errorf("choose a synced folder"))
		return
	}
	if !m.CanFreeUpSpace {
		n.showError(fmt.Errorf("the selected folder cannot free up space"))
		return
	}
	n.withClient(func(ctx context.Context) error { return n.client.FreeUpSpace(ctx, m.ID) }, n.showError)
}
func (n *nativeSettings) syncNow() {
	n.withClient(func(ctx context.Context) error { return n.client.SyncNow(ctx) }, n.showError)
}

// applyAutostart reflects the daemon's actual state into the checkbox,
// hiding it entirely on a platform that cannot do this (Autostart returns
// Supported: false rather than an error there -- see (*daemon).Autostart).
func (n *nativeSettings) applyAutostart(v ui.AutostartView) {
	n.autostart.SetVisible(v.Supported)
	if !v.Supported {
		return
	}
	n.settingAutostart = true
	n.autostart.SetChecked(v.Enabled)
	n.settingAutostart = false
}

func (n *nativeSettings) setAutostart() {
	if n.settingAutostart {
		return
	}
	enabled := n.autostart.Checked()
	n.withClient(func(ctx context.Context) error { return n.client.SetAutostart(ctx, enabled) }, func(err error) {
		if err != nil {
			// Revert the checkbox to match reality rather than leaving it
			// showing a state that failed to take.
			n.settingAutostart = true
			n.autostart.SetChecked(!enabled)
			n.settingAutostart = false
			n.showError(err)
		}
	})
}
func (n *nativeSettings) setDebugLogging() {
	if n.settingDebug {
		return
	}
	enabled := n.debug.Checked()
	n.withClient(func(ctx context.Context) error { return n.client.SetDebugLogging(ctx, enabled) }, n.showError)
}
func (n *nativeSettings) showError(err error) {
	if err != nil {
		walk.MsgBox(n.mw, "Dormer Sync", err.Error(), walk.MsgBoxOK|walk.MsgBoxIconError)
	}
}
