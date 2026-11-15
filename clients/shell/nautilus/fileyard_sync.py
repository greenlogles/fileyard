# FileYard Sync integration for GNOME Files (Nautilus), via nautilus-python.
#
# Talks to the running fileyard-sync over its shell integration socket
# (clients/shellsock). Holds no credentials: the socket is private to the user,
# and everything it can ask is answered from the sync client's own state.
#
# Install: copy this file to ~/.local/share/nautilus-python/extensions/ and
# restart Nautilus (`nautilus -q`). Requires the distribution's nautilus-python
# package (python3-nautilus on Debian/Ubuntu, nautilus-python on Fedora/Arch).

import json
import os
import socket
import time
import urllib.parse

PROTOCOL_VERSION = 1
TIMEOUT = 0.5
# After a failed connect, stay quiet this long. Nautilus asks once per visible
# file; without this a stopped client costs a timeout per icon.
RETRY_AFTER = 10.0
# How often a pending file is asked about again, so its emblem turns to synced
# without the user having to reload the folder.
PENDING_RECHECK_SECONDS = 5


def socket_path():
    runtime = os.environ.get("XDG_RUNTIME_DIR")
    if runtime:
        return os.path.join(runtime, "fileyard-sync", "socket")
    config = os.environ.get("XDG_CONFIG_HOME") or os.path.expanduser("~/.config")
    return os.path.join(config, "fileyard-sync", "socket")


class Client:
    """One persistent connection, reopened on failure, never blocking long."""

    def __init__(self, path=None):
        self.path = path or socket_path()
        self.sock = None
        self.reader = None
        self.failed_at = 0.0

    def _connect(self):
        if time.monotonic() - self.failed_at < RETRY_AFTER:
            return False
        try:
            s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
            s.settimeout(TIMEOUT)
            s.connect(self.path)
        except OSError:
            self.failed_at = time.monotonic()
            return False
        self.sock, self.reader = s, s.makefile("rb")
        return True

    def _drop(self):
        for c in (self.reader, self.sock):
            try:
                if c:
                    c.close()
            except OSError:
                pass
        self.sock = self.reader = None
        self.failed_at = time.monotonic()

    def call(self, **req):
        if self.sock is None and not self._connect():
            return None
        try:
            self.sock.sendall(json.dumps(req).encode() + b"\n")
            line = self.reader.readline()
        except OSError:
            self._drop()
            return None
        if not line:
            self._drop()
            return None
        try:
            return json.loads(line)
        except ValueError:
            self._drop()
            return None

    def status(self, path):
        resp = self.call(cmd="status", path=path)
        if not resp or not resp.get("ok"):
            return "none", False
        return resp.get("status", "none"), bool(resp.get("canPin"))

    def pin(self, path, state):
        resp = self.call(cmd="pin", path=path, pin=state)
        return bool(resp and resp.get("ok"))

    def sync_now(self):
        resp = self.call(cmd="sync-now")
        return bool(resp and resp.get("ok"))


EMBLEMS = {
    "synced": "emblem-default",
    "pending": "emblem-synchronizing",
    "excluded": "emblem-unreadable",
}


def local_path(file_info):
    if file_info.get_uri_scheme() != "file":
        return None
    return urllib.parse.unquote(urllib.parse.urlparse(file_info.get_uri()).path)


try:
    import gi

    try:
        gi.require_version("Nautilus", "4.0")
    except ValueError:
        gi.require_version("Nautilus", "3.0")
    from gi.repository import GLib, GObject, Nautilus
except (ImportError, ValueError):
    # Imported outside Nautilus (tests): the Client above is still usable.
    Nautilus = None


if Nautilus is not None:

    class FileYardSyncExtension(GObject.GObject, Nautilus.InfoProvider, Nautilus.MenuProvider):
        def __init__(self):
            super().__init__()
            self.client = Client()
            self.known = {}
            self.rechecks = set()

        def update_file_info(self, file_info):
            path = local_path(file_info)
            if path is None:
                return
            status, can_pin = self.client.status(path)
            self.known[path] = (status, can_pin)
            emblem = EMBLEMS.get(status)
            if emblem:
                file_info.add_emblem(emblem)
            if status == "pending" and path not in self.rechecks:
                self.rechecks.add(path)
                GLib.timeout_add_seconds(PENDING_RECHECK_SECONDS, self._recheck, file_info, path)

        def _recheck(self, file_info, path):
            self.rechecks.discard(path)
            file_info.invalidate_extension_info()
            return False

        # Nautilus 4 passes (files); Nautilus 3 passes (window, files).
        def get_file_items(self, *args):
            files = args[-1]
            paths = [p for p in (local_path(f) for f in files) if p]
            states = [self.known.get(p) or self.client.status(p) for p in paths]
            inside = [p for p, (st, _) in zip(paths, states) if st != "none"]
            if not inside:
                return []

            top = Nautilus.MenuItem(name="FileYardSync::Menu", label="FileYard")
            sub = Nautilus.Menu()
            top.set_submenu(sub)

            sync = Nautilus.MenuItem(name="FileYardSync::SyncNow", label="Sync now")
            sync.connect("activate", lambda *_: self.client.sync_now())
            sub.append_item(sync)

            if all(can for p, (st, can) in zip(paths, states) if p in inside):
                keep = Nautilus.MenuItem(name="FileYardSync::Keep", label="Always keep on this device")
                keep.connect("activate", lambda *_: self._pin(inside, "offline"))
                sub.append_item(keep)
                free = Nautilus.MenuItem(name="FileYardSync::Free", label="Free up space")
                free.connect("activate", lambda *_: self._pin(inside, "online"))
                sub.append_item(free)
            return [top]

        def get_background_items(self, *args):
            return self.get_file_items(*(args[:-1] + ([args[-1]],)))

        def _pin(self, paths, state):
            for p in paths:
                self.client.pin(p, state)
