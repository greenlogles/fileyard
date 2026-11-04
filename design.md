# FileYard unified product design

Status: product and interaction design specification  
Audience: web, Android, and future iOS/desktop contributors  
Scope: a shared design language and experience model; this document does not claim that every described state is implemented  
Last reviewed: 2026-08-19

> “FileYard” is a working name. Product code must obtain the name from configuration; examples in this document use FileYard only for readability.

## 1. Product promise

FileYard is the calm, fast file home for people who run their own server. It should feel as trustworthy as a native file manager, as understandable as a household appliance, and as capable as a focused professional tool.

The experience must make four things obvious:

1. **Where am I?** A user is always in a space, folder, or clearly named global view.
2. **Where will this go?** Upload, move, restore, backup, and share flows name their destination before committing.
3. **What is happening to my bytes?** Transfers, conflicts, offline state, and destructive actions are explicit and recoverable.
4. **Who can see or change this?** Roles and public-link capabilities are stated in plain language.

FileYard is not a productivity suite, social feed, or abstract object store. The ordinary folder tree remains the central model. The interface may help a user find and act on files, but it must not obscure the real path on disk.

## 2. Experience principles

### 2.1 Files first

The current folder and its contents get the largest, quietest region of every file-browsing screen. Navigation, account controls, and administration support the task without competing with it.

### 2.2 Familiar before novel

Use conventions people already know from Explorer, Finder, Android, Nextcloud, Seafile, and Google Drive:

- folders open with a normal click or tap;
- checkboxes or long-press select;
- selected items expose a contextual action bar;
- `…` means more actions;
- breadcrumbs show ancestry;
- trash means recoverable deletion;
- search is visually prominent and remains search, not a command launcher.

“Space” is FileYard’s one necessary new concept. Explain it once as “a top-level folder tree with its own members and storage,” then make it behave like a dependable top-level location.

### 2.3 Honest system state

Never imply that work is complete merely because a request started. Distinguish queued, uploading, processing, backed up, already on server, failed, paused, and waiting for network. Do not collapse “uploaded” and “found already on server” into one flattering number.

Likewise, describe real limitations in context:

- out-of-band changes made through rsync or SMB are not versioned;
- a moved out-of-band file can break a public link;
- direct-play video support depends on the browser codec;
- AVIF can preview in supporting browsers but has no generated grid thumbnail;
- HEIC thumbnails may arrive gradually;
- a storage backend may not support versions.

### 2.4 Safe by default, fast when learned

The default path protects data; expert accelerators remain available. Destructive actions require clear targets, while common reversible actions should not be buried under confirmation dialogs. Keyboard shortcuts, drag and drop, range selection, and context menus make the web app efficient without being prerequisites.

### 2.5 Same language, native behavior

Web and mobile share names, colors, icon meanings, state models, and task ordering. Both are complete clients for browsing and managing remote files in spaces; photo backup is an additional mobile capability, not the mobile product’s organizing purpose. The platforms do not share a rigid layout. Web uses persistent navigation, dense lists, hover, right-click, and keyboard controls. Mobile uses platform navigation, bottom sheets, long-press selection, Android’s system share sheet and file picker, and large touch targets.

### 2.6 Progressive disclosure

The primary surface contains common actions. Secondary actions live in `…`; technical details live in an information panel; server administration stays separate from personal settings. A first-time household user should not confront storage backends, WebDAV, hash state, or scanner mechanics while opening a photo.

### 2.7 Speed is part of visual design

Keep navigation stable while content loads. Show skeletons only where the shape is known, inline progress for transfers, and cached content where safe. Do not cover an entire screen with a spinner when one section is refreshing. Avoid decorative animation that makes a local server feel slower.

## 3. What we take from comparable products

This analysis is based on public product documentation, not a requirement to imitate visual trade dress.

### Nextcloud

Nextcloud Files provides a strong conventional file-manager model: left-side views, breadcrumbs, list/grid modes, visible selection checkboxes, contextual bulk actions, a `+` creation menu, and a details sidebar containing information, activity, sharing, and versions. Its user manual documents the full pattern: [Nextcloud Files web interface](https://docs.nextcloud.com/server/latest/user_manual/en/files/access_webgui.html).

Adopt:

- persistent global views and breadcrumb navigation on wide screens;
- an inspector/details panel so information and sharing do not repeatedly interrupt browsing with modals;
- visible selection and a contextual bulk action bar;
- one create/upload entry point plus drag-and-drop upload;
- list as the default and grid as a folder-specific preference.

Avoid:

- app-suite navigation unrelated to files;
- many overlapping global views before FileYard has real data to support them;
- per-row action clutter that appears unpredictably only on hover;
- exposing optional server modules as if every installation has them.

### Seafile

Seafile’s libraries map closely to FileYard spaces: each is a top-level container that users can enter, manage, and share. Its documentation also distinguishes internal shares, public share links, and upload-only links particularly well. See [managing libraries](https://help.seafile.com/file_folder_managing/libraries_managing/) and [sharing files and folders](https://help.seafile.com/sharing_collaboration/sharing_files_and_folders/).

Adopt:

- spaces as prominent first-class locations rather than pretending all roots form one directory;
- clear separation of “people with an account,” “public link,” and “file request” sharing;
- a dedicated “Shared with me” route;
- permission labels next to their practical effect.

Avoid:

- the word “library,” because it suggests media or managed content rather than a plain mirrored tree;
- complex permission variants FileYard does not enforce;
- hiding permission caveats in documentation instead of showing them at the decision point.

### Google Drive

Drive provides excellent cross-device consistency around global search, list/grid switching, sorting, starred items, mobile `…` menus, and system-integrated sharing. Its Android help describes Home, Starred, Shared, and Files destinations and a consistent more-actions model: [Google Drive on Android](https://support.google.com/drive/answer/2424384?co=GENIE.Platform%3DAndroid&hl=en). Its file-view documentation explains list/grid and sorting: [view and reorder files](https://support.google.com/drive/answer/2375177?hl=en).

Adopt now:

- a prominent global search field;
- consistent row/tile anatomy and `…` overflow;
- layout and sort controls in a predictable location;
- mobile use of the system share sheet and document picker;
- actions phrased as outcomes, such as “Save to Downloads.”

Adopt later only when supported by product data:

- Recent and Starred as explicit user-controlled or chronological views;
- offline availability with a visible per-item state and an Offline destination.

Avoid:

- an algorithmic “Home” feed that guesses what matters;
- Drive-specific concepts such as shortcuts, ownership transfer, Docs creation, and colored folders;
- using “Remove” when the actual operation is “Move to trash.”

### Synthesis

The target is **Seafile’s understandable roots + Nextcloud’s capable file workspace + Google Drive’s search and mobile fluency**, reduced to FileYard’s focused feature set.

## 4. Core product language

Use these terms everywhere, including API-derived error messages translated for display:

| Concept | Preferred label | Do not use in UI |
|---|---|---|
| Top-level storage and membership boundary | Space | Library, drive, bucket, volume |
| User’s default space | Personal space | My Drive |
| Access granted by another user | Shared with me | Incoming share |
| Public downloadable/browsable URL | Share link | Public share token |
| Public upload-only URL | File request | File drop, upload token |
| Recoverable deletion | Move to trash | Delete (unless permanent) |
| Irrecoverable deletion | Delete permanently | Remove forever |
| Android automatic media transfer | Photo backup | Sync |
| Opt-in bidirectional media collection | Two-way photo sync | Backup, mirror |
| A manually transferred device file | Upload | Backup |
| File stored locally for disconnected use (future) | Available offline | Downloaded |
| Right-side desktop metadata surface | Details | Properties, inspector (code may say inspector) |

Roles always include consequences:

- **Viewer — can view and download**
- **Editor — can add, change, move, and delete files**
- **Manager — can edit files and manage members**
- **Owner — manages the space and cannot be removed**

Do not call photo backup “sync.” Backup is intentionally one-way: deleting either copy does not delete the other. Reserve **Two-way photo sync** for the advanced opt-in mode where changes and deletions really propagate between the selected phone collection and remote folder.

## 5. Information architecture

### 5.1 Shared conceptual map

```text
Account / server
├── Search
├── Spaces
│   ├── Personal space
│   ├── Shared spaces
│   └── Folder grants entered at their granted path
├── Shared with me
├── Transfers / backup status
├── Trash (scoped to a selected space)
├── Settings
└── Administration (admins only; web first)
```

Trash is not truly global in the current model, so its UI must either show a space selector or live within the active space. Never present a global Trash label that silently displays only the last-opened space.

Folder grants appear in Shared with me with both the granted folder name and its containing space. Entering one lands at the granted path; inaccessible ancestors are not implied to be available.

### 5.2 Web navigation

Every workspace destination is URL-backed. Space and folder paths, Trash,
search, Settings, and Administration participate in browser history; refresh,
Back, Forward, and bookmarks restore the represented location rather than
resetting component state or leaving the application.

Wide layout, 1024 px and above:

- **Navigation sidebar, 256 px:** product mark/name, Files section, spaces, Shared with me, current-space Trash, then Settings and Administration. Account control sits at the bottom.
- **Top app bar, 64 px:** centered or flexible global search; notifications; help/status when present; account avatar/menu. Do not duplicate sign-out as a primary navigation row.
- **Workspace header, 56 px:** breadcrumb/title on the left; create/upload, sort, view, and Details controls on the right.
- **Content canvas:** file list/grid, search results, settings, or admin.
- **Optional details panel, 360–420 px:** opens without losing selection or scroll position.

Medium layout, 720–1023 px:

- sidebar collapses to an icon rail or temporary drawer;
- search can contract to an icon that expands into the app bar;
- details becomes an overlay panel;
- low-priority list columns disappear in order: owner/share metadata, size, modified date.

Compact web, below 720 px:

- use a top app bar and navigation drawer;
- display a one-column touch list or photo grid;
- breadcrumb becomes back button + current folder name, with full path available on tap;
- actions use bottom sheets where possible;
- never render a desktop table squeezed into the viewport.

### 5.3 Mobile navigation

Phone:

- top app bar: current space/folder, back/up when nested, search and overflow;
- bottom navigation: **Files**, **Shared**, **Backup**. Files is the default and primary destination; Backup is a peer tool, not the app home;
- Files opens a space switcher followed by the selected space’s remote folder tree. The active space and current path must remain unambiguous at every depth;
- account/server and Settings live in the avatar/overflow menu;
- a context-aware extended FAB reads **Upload** in Files and **Back up now** in Backup when that action is available;
- selecting items replaces the top app bar with a contextual action bar and count.

Tablet/foldable:

- navigation rail replaces bottom navigation;
- use list-detail when width permits: browser on the left, preview/details on the right;
- support split-screen without clipping dialogs or hiding the destination of a move.

Android and future iOS clients are remote space-based file managers. A user can enter every permitted space or folder grant and perform all operations allowed by their role: browse, search, preview/open, upload, download/save, create folders, select multiple items, rename, move, copy when supported, move to trash, restore, share, and inspect details/versions when available. Features may arrive incrementally, but the information architecture must reserve a coherent place for them rather than treating mobile browsing as secondary.

Photo backup is a first-class mobile capability, not a toggle card placed below spaces. It uses the same space and destination picker as manual upload and move, so the meaning of `Space / Folder` never changes between features.

### 5.4 Mobile Files destination

The Files destination contains two levels without inventing a fake merged root:

1. **Spaces:** personal and shared spaces, with role and optional concise storage/availability state. Folder grants appear in a clearly separated **Shared folders** section and name their containing space.
2. **Remote browser:** the real tree inside the chosen space, with breadcrumb/back navigation, list/grid layout, sorting, selection, file actions, upload, and details.

Remember the last opened reachable location, but make switching spaces one tap from the browser title. If that location is no longer permitted, return to Spaces and explain why. Never flatten identically named folders from different spaces into one list.

Mobile search follows the current scope unless the user expands it:

- search opened from a space searches that space first and labels the scope;
- the user can choose **All spaces**;
- global results show the space and parent path;
- opening a result places the user in its real remote location, not a detached preview-only feed.

The mobile remote browser uses the same permission model as web. A viewer sees no create, upload, rename, move, or trash actions. An editor sees file operations. A manager additionally sees space/folder sharing management. The server remains authoritative even when cached UI state is stale.

## 6. Visual foundation

The desired character is quiet, sturdy, and warm-neutral. It should not look like an enterprise dashboard or a consumer ad surface.

### 6.1 Color tokens

Colors are semantic tokens, never direct component constants. The web CSS custom properties and Android `ColorScheme` should be generated from the same source values when implementation begins.

| Token | Light | Dark | Purpose |
|---|---:|---:|---|
| `surface.canvas` | `#F8FAFC` | `#0F141A` | App background |
| `surface.base` | `#FFFFFF` | `#171D24` | Main content |
| `surface.raised` | `#FFFFFF` | `#202832` | Menus, dialogs, cards |
| `surface.subtle` | `#F1F5F9` | `#252E38` | Navigation, thumbnail wells |
| `surface.selected` | `#E7F0FF` | `#18365D` | Selected row/tile |
| `border.default` | `#DCE3EA` | `#34404C` | Dividers and controls |
| `text.primary` | `#17202A` | `#EDF2F7` | Primary text |
| `text.secondary` | `#526170` | `#AAB6C2` | Metadata |
| `text.disabled` | `#83909D` | `#73808C` | Disabled/faint text |
| `accent.default` | `#2563C7` | `#6EA0FF` | Primary action/focus/link |
| `accent.hover` | `#174EA6` | `#8AB4FF` | Hover/pressed adjustment |
| `positive` | `#18794E` | `#55C790` | Completed/healthy |
| `warning` | `#946200` | `#E8B44C` | Limited/attention |
| `danger` | `#B42318` | `#FF7B72` | Destructive/error |

Color is never the only signal. Every status also has an icon, label, shape, or position. Verify all text/background pairs against WCAG AA: 4.5:1 for ordinary text, 3:1 for large text and meaningful UI graphics.

Allow an operator-configured accent later, but derive hover, selected, focus, and contrast-safe foreground colors rather than accepting arbitrary raw CSS.

### 6.2 Typography

Use the platform system sans stack. This avoids a webfont download on self-hosted LAN installs and feels native on Android.

| Role | Web | Android intent |
|---|---|---|
| Display / setup title | 28/36, 650 | `headlineMedium` |
| Page title | 22/30, 650 | `headlineSmall` |
| Section title | 16/24, 650 | `titleMedium` |
| Body | 14/21, 400 | `bodyMedium` |
| File name | 14/20, 500 | `bodyLarge`, medium |
| Metadata | 12/18, 400 | `bodySmall` |
| Button | 14/20, 600 | `labelLarge` |

Preserve filenames exactly. Truncate only visually with an ellipsis and expose the full name via title/tooltip on pointer devices and details on all devices. Use tabular numerals for sizes, dates, counts, and progress.

### 6.3 Spacing, shape, elevation

- Base spacing unit: 4 px/dp; common steps: 4, 8, 12, 16, 24, 32, 48.
- Minimum pointer target: 40 × 40 px; minimum touch target: 48 × 48 dp.
- Default corner radius: 8; inputs/buttons: 8; dialogs/cards: 12; pills: fully rounded.
- Use borders and surface changes before shadows. Reserve elevation for menus, floating bars, dialogs, and drag previews.
- Standard web list row: 48 px compact, 56 px comfortable. Mobile list row: at least 64 dp; 72 dp with thumbnail.

### 6.4 Icons and imagery

Use one outlined icon family on web and Material symbols/icons on Android, mapped by semantic name. Do not use emoji as production icons: glyphs vary by operating system, baseline, color, and accessibility name.

Core semantic icons: space, folder, generic file, image, video, audio, PDF, text/code, archive, upload, download, share, file request, trash, restore, versions, search, list, grid, sort, details, warning, offline, synced, and overflow.

File-type icons are supportive; filename and extension remain authoritative. Thumbnails use a neutral background and never stretch. Folders use one neutral/accent color unless a future user-controlled folder-color feature is deliberately added.

## 7. Component and interaction specification

### 7.1 File row

An ordinary row contains, in order:

1. selection checkbox on web, revealed consistently on hover/focus but reserving its space; on mobile selection begins with long-press;
2. 32–40 px web or 48 dp mobile thumbnail/type icon;
3. filename and optional compact state badge;
4. size for files, item count only if already available without expensive traversal;
5. modified date;
6. share/compatibility/status icon when meaningful;
7. `…` button with a persistent target area.

Click/tap the main row to open. Checkbox or long-press selects. The overflow button never opens the file. Right-click on web opens the same actions as `…`, preserving keyboard access through the button.

Directories sort before files by default. The chosen sort applies within each group. Show the active sort direction in both icon and accessible label.

### 7.2 Grid tile

- Minimum web width 160 px; use responsive columns.
- Media aspect ratio 4:3; photos crop only in the thumbnail, never in full preview.
- Filename occupies up to two lines on touch layouts and one line on dense desktop.
- Reserve a selection affordance and `…` action; do not make users discover control-click.
- Grid is ideal for visual folders, not a separate “gallery” with different file semantics.

Store list/grid preference per space or folder category, not as one surprising global setting. A photo folder switching to grid must not force a dense documents folder into grid.

### 7.3 Contextual action bar

Appears when one or more items are selected. It contains:

- selection count and clear-selection control;
- Download;
- Move;
- Share for a single eligible item;
- Move to trash;
- `…` for less common or availability-dependent actions.

Never place destructive and primary actions immediately adjacent without spacing. Actions that do not apply to a mixed selection are hidden with an explanation available in `…`, rather than silently failing after activation.

### 7.4 Details panel

The panel preserves browser context and has these sections/tabs only when supported:

- **Details:** preview, full name, type, size, modified time, real space/path, compatibility warnings, content hash status only in an advanced disclosure;
- **Sharing:** members/grants that affect this item, public links, file request for folders;
- **Versions:** version list and restore controls when the space supports versioning;
- **Activity:** add only when the server exposes a useful per-item activity history. Do not fabricate it from incomplete notifications.

On mobile, Details is a full-height sheet or destination. On desktop, opening it should not shift the selected file out of view.

### 7.5 Create/upload menu

The main button says **New** on web and uses a plus icon with accessible label. Menu order:

1. New folder
2. Upload files
3. Upload folder (web where supported)
4. File request (when a folder can be shared for uploads)

Drag-and-drop anywhere over the content canvas produces a clear full-canvas destination overlay naming the current folder. Dropping onto a visible folder names that folder as the destination. Viewers see no upload affordance and receive an explanatory cursor/message if they try to drop.

### 7.6 Menus, dialogs, sheets, and notifications

- Menus perform immediate, low-risk actions or open a dedicated flow.
- Dialogs are for short decisions or short forms: rename, new folder, permanent deletion.
- Side panels are for inspect/edit work that benefits from browsing context: sharing and versions.
- Mobile bottom sheets replace pointer-oriented menus.
- Toast/snackbar messages confirm reversible results and offer **Undo** where the backend can guarantee it. Do not promise Undo for actions implemented only as a new network request unless failure is handled visibly.
- Persistent banners report persistent conditions: offline, storage unreachable, incomplete scan, or admin attention.

Button labels state the outcome: **Create folder**, **Move here**, **Restore**, **Delete permanently**, not **OK** or **Submit**.

## 8. Key journeys

### 8.1 First run and sign-in

Web setup explains in three concise ideas: files stay in ordinary folders, the first user becomes admin, and the server can be reached only at the shown address until configured otherwise. Keep advanced database/storage options collapsed unless required.

Android sign-in sequence:

1. Server address, with an example and HTTPS/security explanation appropriate to LAN use.
2. Email and password.
3. Two-factor code if requested.
4. Success screen explaining that the password was discarded and this device now uses a revocable token.
5. Optional photo-backup setup; skipping leads to Files, not a dead end.

Do not request media permissions during sign-in. Request them when the user enables backup, with a before-system-dialog explanation of why each permission is needed.

### 8.2 Browse and find

The default signed-in destination is the personal space if one exists, otherwise the last reachable space. Do not use an algorithmic home feed.

On mobile, first launch after sign-in opens Files and presents spaces; later launches may restore the last reachable space and path. The remote browser is not a read-only companion view. Subject to role and server capability it provides:

- create folder and upload from the system document/photo pickers;
- multi-select via long-press, followed by download/save, move, share, and trash actions;
- rename and move using native dialogs/sheets and the common remote destination picker;
- list and grid layouts, with grid particularly useful for remote photo folders;
- pull-to-refresh as an explicit refresh gesture, while ordinary navigation also fetches current server state;
- preview inside the app when supported, otherwise **Open with…** or **Save to device**;
- details, sharing, versions, and restore where the account role and storage capability allow them.

Downloads and remote files are different states. **Save to device** creates a user-visible copy through the platform picker or Downloads integration. A temporary file used to open a remote item is cache and must not be labeled downloaded or available offline. If persistent offline files are added later, they receive their own explicit state and lifecycle.

Global search:

- placeholder: **Search files and folders**;
- searches all reachable spaces;
- results show filename, parent path, space, type, and modified date;
- selecting a result opens the item; **Show in folder** navigates to and focuses it;
- query persists in the URL on web and across rotation on Android;
- clearly say that search covers names and paths, not document contents.

Future filters should be introduced only as supported: type, space, modified date. Do not show nonfunctional filter chips.

### 8.3 Upload and transfer center

Every transfer is modeled as an item with name, destination, bytes, state, and optional action. Web uses a collapsible transfer tray anchored bottom-right; Android uses the Backup/Transfers destination plus system notification for background work.

States:

```text
Queued → Uploading → Verifying/publishing → Complete
             ↘ Paused / Waiting for network
             ↘ Failed (Retry, details)
             ↘ Conflict (Review)
```

Show per-file progress and aggregate progress for multiple uploads. Resumable does not mean invisible: after interruption, say **Paused — will resume**. Keep failed items until dismissed or retried. Successful items may collapse after a short delay but remain in recent transfer history for the session.

### 8.4 Rename, move, and copy

Rename selects the filename stem by default while preserving the extension selection boundary for ordinary files. Warn, do not silently rewrite, for case-insensitive collisions and Windows-incompatible names.

Move uses a destination picker that shows spaces the user may write to and a folder tree or drill-down list. It always ends with **Move here** and prints the full destination. Disable invalid descendants when moving a directory into itself. Cross-space availability must follow actual server support; do not imply an atomic move if it is copy-and-delete.

Copy uses the same picker and language. If copy is unavailable on a client or API, omit it rather than substituting download/upload without disclosure.

### 8.5 Trash and restore

**Move to trash** is reversible and should need confirmation only for unusually broad selections or when product research shows repeated accidents. Confirm **Delete permanently** every time and name the item/count and irreversibility.

Trash shows original path, deleted time, size, and deleting actor where known. Restore collision flow offers:

- restore with a server-generated alternate name;
- choose another destination;
- cancel.

Never overwrite the current file during restore without an explicit conflict choice.

### 8.6 Sharing

Sharing is one panel with three clearly separated modes:

#### People

Search/add a registered user and choose Viewer, Editor, or Manager where permitted. Each member row shows role, source (whole space or folder grant), and remove/change controls. Explain inherited space access rather than presenting it as removable from a child folder.

#### Share link

Create an unguessable public link. Options supported by FileYard appear before creation or in link settings: password, expiry, maximum downloads, revoke. The summary sentence updates live, for example: “Anyone with this link and password can view and download until 30 Sep 2026.” Copy uses one primary button and confirms success.

#### File request

Folders only. Explain: “Anyone with the link can upload into this folder. They cannot see what is already here.” Use a distinct upload-tray icon and never call it a share link in the generated page title.

Broken public links show a neutral, branded not-found state, not a server error or internal path. Owners see that an out-of-band move may have broken the link and can revoke it.

### 8.7 Preview and versions

Preview opens in an immersive surface but retains filename, close/back, download, share, and details. Web supports arrow-key next/previous within the currently loaded folder; never imply navigation into unloaded pages without fetching them. Mobile supports horizontal navigation only if it does not conflict with media gestures.

If a format cannot preview, show type, size, modified date, and **Download** / **Open in another app**. For incompatible video say that FileYard does not transcode and identify that the browser/device cannot play the file.

Versions list newest first with date, size, and actor where known. Restore is described as creating the next current version, not erasing the intervening history. When unsupported by storage, show one concise explanation in space settings; do not render disabled version buttons on every file.

### 8.8 Android photo backup

Backup gets a dedicated dashboard:

- top status: On, Off, Needs permission, Waiting for Wi-Fi, Running, or Attention;
- destination shown as `Space / Folder`;
- current item and aggregate progress while running;
- separate lifetime/session counts for **Uploaded** and **Already on server**;
- last successful check time and last error;
- primary **Back up now** action;
- settings: destination, Wi-Fi only, include videos;
- an **Advanced** section containing transfer mode. The default is **Photo backup (one way)**. The future destructive mode is **Two-way photo sync** and must be labelled **Planned** or omitted until the server and client safety machinery exists; a disabled toggle must not suggest it works.

Turning backup off stops future scheduling; state the fate of an in-progress upload before changing it. Android scheduling language stays honest: background timing is controlled by the OS, so use “usually within an hour” rather than “instant.”

If the target space disappears or becomes read-only, pause and ask for a new destination. Never silently fall back to another space.

#### Transfer mode settings

The normal setting summary reads:

> **Photo backup (one way)**  
> New photos and videos are copied to the server. Deleting them from this phone does not delete the server copy.

Advanced settings may offer this only when implemented:

> **Two-way photo sync**  
> Keep this device collection and the selected server folder in sync. Changes and deletions apply everywhere.

Selecting two-way sync opens a dedicated confirmation sheet rather than immediately changing a switch:

- name the local source collection and exact `Space / Folder` destination;
- list the other enrolled devices syncing that destination;
- show the warning: **Deleted photos and videos will be deleted on the server and on every device syncing this folder.**;
- explain that server deletions first move items to Trash and remain recoverable for the configured retention period;
- require an explicit **Enable two-way sync** confirmation. A checkbox such as **I understand deletions apply everywhere** is appropriate; a typed phrase is excessive for initial enablement because deletion remains recoverable through Trash.

Once active, the Backup dashboard becomes a **Photo sync** dashboard and clearly shows **Two-way**, its local collection, remote destination, last complete scan, and enrolled devices. Pausing and unlinking are non-destructive:

- **Pause sync** stops propagation and retains the relationship;
- **Unlink this device** stops sync and removes its tracking state but deletes no local or remote files;
- changing source or destination is treated as a new enrollment and runs a non-deleting baseline scan.

Two-way deletion must never be inferred from a single incomplete listing. Permission loss, an unavailable/removable media source, app reinstall, cleared app data, a failed query, or an unexpectedly empty collection pauses sync with **Source unavailable — no files were deleted**. Only a file previously matched by this device and then confirmed deleted may generate a deletion. Unexpected bulk deletion pauses before propagation and names the item count.

Remote deletion follows the same journal and conflict rules as desktop sync: it reaches enrolled devices in order, but a locally changed item is protected and surfaced as a conflict rather than silently erased. Restoring an item from server Trash is a new change and restores it to enrolled devices when the platform permits. These requirements make two-way sync a separate planned feature, not a UI-only setting layered onto the current additive backup queue.

### 8.9 Conflicts

The server refuses conflicts; the UI helps the user understand them. Use this structure:

> **This file changed somewhere else**  
> Your copy was not overwritten. Keep both copies, review the server copy, or cancel this upload.

If hashes prove content is identical, settle without transfer and say **Already up to date**. If the remote item was deleted, say so explicitly. The primary safe resolution is **Keep both**, which invokes server-side conflict forking and displays the reserved result name. Never offer silent last-writer-wins.

## 9. States and feedback

Every data-bearing surface defines these states during implementation:

| State | Presentation |
|---|---|
| Initial loading | Skeleton matching rows/tiles; keep shell stable |
| Background refresh | Small inline progress; existing content remains usable |
| Empty | Specific explanation + one permitted next action |
| No search results | Echo query, clear filters, suggest spelling/path |
| Permission empty | Explain access level; no upload/create controls |
| Partial page | “100 of 4,230 loaded” and Load more / Load all |
| Offline | Persistent banner and only actions guaranteed locally |
| Recoverable failure | Inline error near failed content with Retry |
| Authentication expired | Preserve intended destination, reauthenticate, return |
| Server unavailable | Name server, retain local backup queue, retry safely |

Empty copy examples:

- Folder: **This folder is empty** / **Upload files** (editor) or no action (viewer).
- Search: **No files match “quarterly”** / **Clear search**.
- Trash: **Trash is empty** / “Items moved to trash can be restored here.”
- Shared: **Nothing has been shared with you**.
- Backup: **Photo backup is off** / “Choose where your camera photos should go.”

Do not use a successful green state for “no errors observed yet.” Success requires a completed operation or positive health check.

## 10. Accessibility and input

Target WCAG 2.2 AA on web and equivalent Android accessibility guidance.

### Web

- All functions work by keyboard without requiring hover, drag, or right-click.
- Provide a skip link to main content.
- Use a real navigation landmark, search landmark, main landmark, buttons, table semantics in list view, and dialogs with labelled titles.
- Focus order follows visual order. Opening a modal/panel moves focus inside; closing returns it to the invoking item.
- The focused file row/tile has a visible 2 px accent outline distinct from selection.
- Selection changes, uploads, and errors use appropriately restrained live regions. Do not announce every progress tick.
- Respect `prefers-reduced-motion` and `prefers-contrast` where practical.
- Browser zoom to 200% must not cause two-dimensional scrolling for core tasks.

Keyboard model:

| Key | Result |
|---|---|
| Arrow up/down | Move row focus |
| Home/End | First/last loaded item |
| Enter | Open focused item |
| Space | Toggle selection |
| Shift + arrows/click | Extend range selection |
| Ctrl/Cmd + A | Select loaded items, then offer explicit all-results action if supported |
| Backspace or Alt + Left | Parent folder, without overriding browser history unexpectedly |
| Escape | Clear selection, close menu/panel in layers |
| F2 | Rename selected single item |
| Delete | Open Move to trash confirmation only where policy calls for it |

Shortcuts never fire while typing in a field, editing content, or interacting with a dialog.

### Android

- Touch targets are at least 48 dp.
- TalkBack labels combine name, type, relevant state, and action without reading decorative icons.
- Dynamic font scaling does not clip filenames or primary actions; allow rows to grow.
- Long-press selection has haptic and visual feedback but is never the sole path to actions because `…` remains present.
- Use system back predictably: close sheet/panel, exit selection, go to parent folder, then leave destination/app.
- Respect system dark theme, high contrast, reduced animation, locale, 12/24-hour time, and regional date formatting.

## 11. Responsive and localization rules

- Design for translated labels 35% longer than English; avoid fixed-width buttons.
- Paths and filenames may mix left-to-right and right-to-left text. Isolate path segments for bidi rendering and never reorder the stored value.
- Use locale-aware display dates but expose an exact timestamp in details. Relative time is acceptable only with the exact value available.
- Use binary file units consistently (`KiB`, `MiB`, `GiB`) if technically exact, or document decimal units; do not mix calculations under the same label. A product decision is required before implementation. The current UI’s `KB/MB` labels should be audited.
- At compact widths, remove metadata columns before truncating the filename into uselessness.
- Safe-area insets apply to Android bottom bars/FABs and mobile-web fixed surfaces.

## 12. Motion

Motion explains continuity; it does not decorate.

- hover/press color: 100–150 ms;
- menu/sheet/dialog: 150–220 ms;
- details panel: 200–250 ms;
- progress changes are continuous but rate-limited;
- no animated file rearrangement after every scanner refresh;
- reduced-motion mode removes translation/scale and retains short opacity changes only where useful.

Drag feedback shows the count, file/folder identity, and valid destination. Invalid destinations use both a prohibited cursor/icon and text.

## 13. Settings architecture

Personal settings:

- Profile
- Security: password, 2FA, device/app tokens
- Sharing: public links created by the user where supported
- Appearance: system/light/dark when a manual override is implemented
- Connections: WebDAV instructions and tokens, phrased for users rather than protocols first

Space settings:

- General: name and storage capability summary
- Members and folder access
- Public links and file requests
- Versions, including supported/unsupported reason
- Trash retention if editable at this level
- Danger zone: delete space, with exact disk/data consequence

Administration:

- People and invites
- Server settings and pinned/editable explanation
- Storage and scanner health
- Authentication/OIDC
- Notifications/email
- Backup/export/import
- API documentation visibility
- System information and warnings

When configuration pins a value, show it read-only with “Set by command-line option” or the environment variable name. Never render an editable-looking control that reverts later.

## 14. Privacy, security, and trust cues

- Never expose `.yf`, storage credentials, raw share tokens after creation where not needed, internal filesystem roots, stack traces, or server implementation details to ordinary users.
- Password fields support password managers and reveal controls; do not disable paste.
- Public link pages show the space/owner identity only to the extent deliberately configured, not account email by accident.
- Explain when a link is public before copying it.
- Token/device management shows last used, created, and revoke. The Android device name should be recognizable.
- A dangerous action uses the danger color only at the final decision, not to color an entire settings section red.
- Viewer/editor/manager controls derive from fresh authorization, not hidden buttons alone. Disabled/hidden UI is guidance, never enforcement.

## 15. Design-system implementation contract

Create one platform-neutral token manifest when implementation begins, then map it to:

- web CSS custom properties;
- Android Material 3 `ColorScheme`, typography, dimensions, and semantic icon map.

Shared semantic component names should include:

```text
AppShell          DestinationNav       TopAppBar
WorkspaceHeader   Breadcrumbs          SearchField
FileList          FileGrid             FileItem
SelectionBar      ActionMenu           DetailsPanel
TransferTray      StatusBanner         EmptyState
ConfirmDialog     DestinationPicker    SharePanel
PreviewSurface    SpaceBadge           RoleBadge
```

The implementations remain native React/CSS and Jetpack Compose. Do not create a cross-platform rendering layer or ship web UI inside Android merely to reuse pixels.

All UI-facing domain types should share a written state vocabulary even if code cannot be shared:

```text
TransferState = queued | active | paused | waiting_network | publishing | complete | failed | conflict
AccessRole     = viewer | editor | manager | owner
PreviewKind    = image | derived | video | audio | pdf | text | none
ItemWarning    = case_collision | windows_incompatible | broken_link | preview_unsupported
```

This vocabulary is illustrative until reconciled with existing API types; do not change wire formats solely to match this document.

## 16. Current-product gap map

This section separates design direction from claims about the current build.

### Present and reusable

- Web: spaces sidebar, Shared with me grants, breadcrumbs, search, list/grid, sorting, selection, keyboard navigation, drag/drop, upload progress, trash, preview, shares, versions, settings, notifications, and admin surfaces.
- Android: token-based sign-in, 2FA, space browsing, thumbnails, upload, download/open, rename, move, share link, trash action, photo-backup settings/status, and full SAF folder sync to a space or subfolder. Folder sync follows the server journal, persists status, and presents durable conflicts with Markdown comparison; physical vendor document providers remain unverified.
- Android folder sync uses foreground data-sync work for long runs, exposes cancellation, and isolates mount failures. Pixel and non-AOSP physical-provider verification remains a documented release gate.
- Android folder-sync cards persist last success, running/failed state, current path, progress count, and last error, with mount-scoped retry. Conflict review compares capped Markdown text previews and uses metadata-only presentation for binary files.
- Token management names each granted capability, defaults new device credentials to the least authority their workflow needs, and keeps account and administration operations session-only.
- Web file/folder uploads share a navigationally persistent transfer tray with explicit lifecycle and recovery actions. Every row exposes a responsive Details panel for metadata and entry into sharing/version history while preserving selection.
- Accessibility implementation includes dialog focus containment/restoration, live error and transfer status, reduced motion, logical RTL positioning, compact Details/transfers, and large-text-safe Android account controls. Manual assistive-technology/device verification remains a release check.
- Both: system dark mode foundations and responsive/native building blocks.

### Needs redesign or consolidation

- emoji web icons and text-glyph Android file icons;
- web toolbar hierarchy and row actions;
- Android home mixing spaces, backup toggle, account information, and settings;
- modal-heavy web sharing/version flows rather than a coherent details panel;
- inconsistent destination naming and path presentation;
- transfer states split across local screen state rather than a durable presentation model;
- Android theme using default Material colors instead of shared semantic tokens;
- mobile navigation and selection model;
- accessible announcements, focus restoration, and explicit input contracts.

### Future; do not imply as available

- Starred/Favorites;
- Recent global view backed by reliable data;
- offline files and an Offline destination;
- comments;
- full per-file activity history;
- video transcoding;
- AVIF thumbnails;
- out-of-band version capture;
- iOS app.

## 17. Delivery sequence and remaining validation

The implementation work in phases 1–3 is complete. The lists remain as design
history; manual assistive-technology, physical-device, and usability checks are
the outstanding validation work. Phase 4 remains intentionally demand-driven.

### Phase 1 — foundation and consistency

- establish tokens, icon mapping, typography, spacing, focus, and status components;
- align vocabulary and destructive-action copy;
- restructure Android into Files / Shared / Backup, with Files as the primary space-based remote manager;
- give mobile Files a space switcher, remote folder hierarchy, role-aware actions, and selection model;
- establish responsive web shell and predictable workspace header;
- add empty/loading/error patterns and accessibility baseline.

### Phase 2 — core file workspace

- unify web and mobile file row/tile anatomy, remote action order, and permission behavior;
- implement details surface with supported Details, Sharing, and Versions sections;
- consolidate web transfer tray and Android transfer/backup state;
- build shared remote destination-picker behavior for move, upload, restore, and backup;
- improve search results with space and path context.

### Phase 3 — trust and polish

- conflict review UX;
- compatibility and unsupported-preview explanations;
- scanner/storage health surfaces for admins;
- complete keyboard, TalkBack, zoom, contrast, reduced-motion, RTL, and large-text testing;
- usability tests on household users and experienced self-hosters.

### Phase 4 — evidence-backed additions

Only after server support and user demand: Starred, Recent, offline availability, richer activity. Add navigation destinations when they contain reliable value, not to make the sidebar resemble competitors.

## 18. Acceptance checklist for every screen

Before a screen or flow is considered designed and implemented:

- Is location and scope obvious?
- Is the primary action obvious and permission-correct?
- Does every mutation name its target and resulting state?
- Are loading, empty, partial, offline, error, and success states defined?
- Can the task be completed with keyboard, pointer, touch, and assistive technology where applicable?
- Does it work at 320 CSS px, 200% zoom, large Android font scale, dark mode, and long translated labels?
- Are destructive actions recoverable or explicitly irreversible?
- Does the UI describe actual server capabilities without promising a known gap?
- Does navigation preserve selection, scroll, query, and intended return point where users expect it?
- Are bytes and user data safe if the app closes halfway through?
- Is the same concept named and signaled the same way on web and mobile?

## 19. Open product decisions

These do not block the design direction, but should be decided before corresponding implementation:

1. Should the product offer an operator-defined brand name and accent, or name only?
2. Should list/grid preference be stored per space, per folder, or by content heuristic?
3. Should ordinary “Move to trash” happen immediately with Undo, or retain confirmation for folders/large selections?
4. Should compact web use bottom navigation like Android or retain a navigation drawer for parity with desktop web?
5. Should file-size labels use binary units with IEC labels or familiar decimal labels?
6. How long should completed transfers remain visible, and should transfer history persist across sessions?
7. When cross-space move is not atomic, should the UI expose it as “Copy, then move original to trash” or omit it?

Until decided, implementations should choose the safer, more explicit behavior and avoid persisting incompatible preferences or promising atomicity.
