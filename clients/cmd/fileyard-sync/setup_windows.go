//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/greenlogles/fileyard/clients/ui"
	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
)

// setupDialog is the first-run choice offered right after signing in: which
// spaces to keep on this computer, where, and whether to download everything
// or keep files online only. Each chosen space becomes an ordinary mount, so
// everything here can be changed later on the Folders tab.
func (n *nativeSettings) setupDialog(st ui.StatusReport, spaces []ui.SpaceView) {
	var dlg *walk.Dialog
	var full, online *walk.RadioButton
	checks := make([]*walk.CheckBox, len(spaces))
	paths := make([]*walk.LineEdit, len(spaces))

	rows := make([]Widget, 0, len(spaces)*2)
	for i, sp := range spaces {
		rows = append(rows,
			CheckBox{AssignTo: &checks[i], Text: sp.Name, Checked: true},
			LineEdit{AssignTo: &paths[i], Text: filepath.Join(st.DefaultFolder, safeFolderName(sp.Name))},
		)
	}

	onlineHint := "Every file is listed, but downloaded only when you open it."
	if !st.VirtualSupported {
		onlineHint = "Not available on this computer."
	}

	err := (Dialog{
		AssignTo: &dlg, Title: "Choose what to sync", MinSize: Size{Width: 620, Height: 420}, Layout: VBox{},
		Children: []Widget{
			Label{Text: "Pick the spaces to keep on this computer. You can change this later on the Folders tab."},
			ScrollView{Layout: Grid{Columns: 2}, Children: rows},
			Label{Text: "How to keep them:"},
			RadioButton{AssignTo: &full, Text: "Download everything - real files, available offline"},
			RadioButton{AssignTo: &online, Text: "Online only - " + onlineHint, Enabled: st.VirtualSupported},
			Composite{Layout: HBox{}, Children: []Widget{
				HSpacer{},
				PushButton{Text: "Not now", OnClicked: func() { dlg.Cancel() }},
				PushButton{Text: "Start syncing", OnClicked: func() {
					mode := "sync"
					if online.Checked() {
						mode = "virtual"
					}
					var errs []error
					chosen := 0
					for i, sp := range spaces {
						if !checks[i].Checked() {
							continue
						}
						chosen++
						req := ui.MountRequest{SpaceID: sp.ID, LocalPath: paths[i].Text(), Mode: mode}
						if err := n.addMountNow(req); err != nil {
							errs = append(errs, fmt.Errorf("%s: %w", sp.Name, err))
							continue
						}
						// Added: unticked, so correcting a refused path and
						// clicking again does not add this one twice.
						checks[i].SetChecked(false)
					}
					if chosen == 0 {
						n.showError(errors.New("choose at least one space, or click Not now"))
						return
					}
					if len(errs) > 0 {
						n.showError(errors.Join(errs...))
						return
					}
					dlg.Accept()
				}},
			}},
		},
	}).Create(n.mw)
	if err != nil {
		n.showError(fmt.Errorf("open the setup dialog: %w", err))
		return
	}
	full.SetChecked(true)
	dlg.Run()
	n.refresh()
}

// addMountNow is synchronous on purpose: the dialog stays open until the daemon
// has accepted or refused each folder, so a refused path can be corrected in
// place. It is a loopback call, not a server round trip.
func (n *nativeSettings) addMountNow(r ui.MountRequest) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return n.client.AddMount(ctx, r)
}
