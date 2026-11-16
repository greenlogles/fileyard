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

	"github.com/greenlogles/fileyard/clients/ui"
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
	serverInput, tokenInput                                            *walk.LineEdit
	signInButton                                                       *walk.PushButton
	waiting                                                            *walk.Composite
	mounts                                                             *walk.ListBox
	spaces, mode                                                       *walk.ComboBox
	localPath, prefix                                                  *walk.LineEdit
	debug                                                              *walk.CheckBox
	autoscroll                                                         *walk.CheckBox
	logs                                                               *walk.TextEdit
	progress                                                           *walk.ProgressBar
	progressLabel                                                      *walk.Label
	spaceViews                                                         []ui.SpaceView
	mountViews                                                         []ui.MountView
	settingDebug, pollingStatus                                        bool
	// last is the status the window was last drawn from, so the poll can
	// tell when signing in finished and the whole window needs redrawing.
	last         ui.StatusReport
	signInURL    string
	shownErr     string
	setupOffered bool
}

func newNativeSettings(c *ui.LocalClient) *nativeSettings { return &nativeSettings{client: c} }

func (n *nativeSettings) run() error {
	err := (MainWindow{AssignTo: &n.mw, Title: "FileYard Sync", MinSize: Size{860, 620}, Size: Size{980, 760}, Layout: VBox{}, Children: []Widget{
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
		Label{AssignTo: &n.status, Text: "Connecting to FileYard Sync…"},
		Composite{AssignTo: &n.signIn, Layout: VBox{}, Children: []Widget{
			Label{Text: "Connect this computer to your FileYard server."},
			Composite{Layout: Grid{Columns: 2}, Children: []Widget{
				Label{Text: "Server address:"}, LineEdit{AssignTo: &n.serverInput},
			}},
			PushButton{AssignTo: &n.signInButton, Text: "Sign in with your browser", OnClicked: n.signInWithBrowser},
			Label{Text: "Your server's sign-in page opens in your browser, with two-factor and single sign-on if your account uses them.\r\nThis app never sees your password; it receives a device token you can revoke in the web interface."},
			Composite{AssignTo: &n.waiting, Layout: VBox{}, Visible: false, Children: []Widget{
				Label{Text: "Waiting for your browser… Finish signing in there, then come back."},
				Composite{Layout: HBox{}, Children: []Widget{
					PushButton{Text: "Open the sign-in page again", OnClicked: n.reopenSignIn},
					PushButton{Text: "Cancel", OnClicked: n.cancelSignIn},
					HSpacer{},
				}},
			}},
			VSpacer{Size: 12},
			Label{Text: "Or connect with an app token from Settings, Connect a device:"},
			Composite{Layout: Grid{Columns: 2}, Children: []Widget{Label{Text: "App token:"}, LineEdit{AssignTo: &n.tokenInput, PasswordMode: true}}},
			PushButton{Text: "Connect with app token", OnClicked: n.signInWithToken},
		}},
		Composite{AssignTo: &n.signedIn, Layout: VBox{}, Visible: false, Children: []Widget{
			Label{AssignTo: &n.account}, Label{AssignTo: &n.server},
			PushButton{Text: "Sign out", OnClicked: n.signOut},
			Label{Text: "Signing out stops syncing. Local files remain on this computer."},
		}},
	}
}

func (n *nativeSettings) foldersPage() []Widget {
	return []Widget{
		Label{Text: "Synced folders"}, ListBox{AssignTo: &n.mounts, OnCurrentIndexChanged: n.updateProgress},
		Label{AssignTo: &n.progressLabel, Text: "Choose a folder to see its progress."},
		ProgressBar{AssignTo: &n.progress, MinValue: 0, MaxValue: 1},
		Composite{Layout: HBox{}, Children: []Widget{PushButton{Text: "Remove selected", OnClicked: n.removeMount}, PushButton{Text: "Free up space", OnClicked: n.freeUpSpace}, PushButton{Text: "Show problems", OnClicked: n.showIssues}, PushButton{Text: "Resync", OnClicked: n.resyncMount}, PushButton{Text: "Sync now", OnClicked: n.syncNow}, PushButton{Text: "Refresh", OnClicked: n.refresh}}},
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
		logs, logErr := n.client.Logs(ctx, 200)
		n.mw.Synchronize(func() {
			n.applyStatus(st, spaces)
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
			if err != nil {
				return
			}
			if st.SignedIn != n.last.SignedIn || st.SigningIn != n.last.SigningIn {
				n.refresh()
				return
			}
			n.applyMounts(st.Mounts)
		})
	}()
}

func (n *nativeSettings) applyStatus(st ui.StatusReport, spaces []ui.SpaceView) {
	n.last = st
	n.signIn.SetVisible(!st.SignedIn)
	n.signedIn.SetVisible(st.SignedIn)
	if !st.SignedIn {
		n.status.SetText("Connect this computer to your FileYard server.")
		n.setupOffered = false
		n.waiting.SetVisible(st.SigningIn)
		n.signInButton.SetEnabled(!st.SigningIn)
		if st.SignInURL != "" {
			n.signInURL = st.SignInURL
		}
		if st.SignInError != "" && st.SignInError != n.shownErr {
			n.shownErr = st.SignInError
			n.showError(fmt.Errorf("%s", st.SignInError))
		}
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
	if !n.setupOffered && len(st.Mounts) == 0 && len(spaces) > 0 {
		n.setupOffered = true
		n.setupDialog(st, spaces)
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
		if len(m.Issues) > 0 {
			items[i] += fmt.Sprintf(" — %d need attention", len(m.Issues))
		}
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

func (n *nativeSettings) signInWithBrowser() {
	server := n.serverInput.Text()
	n.shownErr = ""
	n.withClient(func(ctx context.Context) error {
		u, err := n.client.SignInWithBrowser(ctx, server)
		if err == nil {
			n.mw.Synchronize(func() { n.signInURL = u })
		}
		return err
	}, func(err error) {
		if err != nil {
			n.showError(err)
		}
		n.refresh()
	})
}
func (n *nativeSettings) reopenSignIn() {
	if n.signInURL == "" {
		return
	}
	if err := openURL(context.Background(), n.signInURL); err != nil {
		n.showError(err)
	}
}
func (n *nativeSettings) cancelSignIn() {
	n.withClient(func(ctx context.Context) error { return n.client.CancelSignIn(ctx) }, func(err error) {
		n.showError(err)
		n.refresh()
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
// showIssues lists the selected folder's problems: files kept twice, and
// server changes skipped because they could not be applied here.
func (n *nativeSettings) showIssues() {
	m, ok := n.selectedMount()
	if !ok {
		n.showError(fmt.Errorf("choose a synced folder"))
		return
	}
	if len(m.Issues) == 0 {
		walk.MsgBox(n.mw, "FileYard Sync", "Nothing needs your attention in this folder.", walk.MsgBoxOK|walk.MsgBoxIconInformation)
		return
	}
	var b strings.Builder
	for i, is := range m.Issues {
		if i == 10 {
			fmt.Fprintf(&b, "...and %d more in the activity log.\r\n", len(m.Issues)-10)
			break
		}
		label := "Not applied"
		if is.Kind == "conflict" {
			label = "Kept both copies"
		}
		fmt.Fprintf(&b, "%s (%s)\r\n%s\r\n\r\n", label, is.Time.Local().Format("2006-01-02 15:04"), is.Message)
	}
	b.WriteString("Clear this list?")
	if walk.MsgBox(n.mw, "Needs your attention", b.String(), walk.MsgBoxYesNo|walk.MsgBoxIconWarning) == 6 {
		n.withClient(func(ctx context.Context) error { return n.client.DismissIssues(ctx, m.ID) }, func(err error) {
			n.showError(err)
			n.refresh()
		})
	}
}

func (n *nativeSettings) resyncMount() {
	m, ok := n.selectedMount()
	if !ok {
		n.showError(fmt.Errorf("choose a synced folder"))
		return
	}
	if walk.MsgBox(n.mw, "Resync folder", "Rebuild this folder from the server? Local files are kept; one that differs from the server is kept twice.", walk.MsgBoxYesNo|walk.MsgBoxIconQuestion) != 6 {
		return
	}
	n.withClient(func(ctx context.Context) error { return n.client.ResyncMount(ctx, m.ID) }, func(err error) {
		n.showError(err)
		n.refresh()
	})
}

func (n *nativeSettings) syncNow() {
	n.withClient(func(ctx context.Context) error { return n.client.SyncNow(ctx) }, n.showError)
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
		walk.MsgBox(n.mw, "FileYard Sync", err.Error(), walk.MsgBoxOK|walk.MsgBoxIconError)
	}
}
