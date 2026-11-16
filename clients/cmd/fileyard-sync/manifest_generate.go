package main

// Walk requires the Common Controls 6 activation context declared in this
// manifest. Without it, legacy tooltip controls reject Walk's TOOLINFO and the
// native settings window fails at startup with "TTM_ADDTOOL failed".
//
// The icon is the first icon resource, which is what the virtual drive's
// Explorer registration points at (exe,0); without one Explorer draws the
// sync root with a blank icon.
//
//go:generate go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -manifest fileyard-sync.exe.manifest -ico ../../tray/icon.ico -o rsrc_windows_amd64.syso
//go:generate go run github.com/akavel/rsrc@v0.10.2 -arch arm64 -manifest fileyard-sync.exe.manifest -ico ../../tray/icon.ico -o rsrc_windows_arm64.syso
