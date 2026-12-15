package app.fileyard.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.outlined.ArrowBack
import androidx.compose.material.icons.automirrored.outlined.InsertDriveFile
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.Download
import androidx.compose.material.icons.outlined.Folder
import androidx.compose.material.icons.outlined.History
import androidx.compose.material.icons.outlined.Lock
import androidx.compose.material3.Checkbox
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import app.fileyard.net.Entry
import app.fileyard.net.Snapshot
import app.fileyard.net.Space
import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle

/*
 * ZFS snapshots, read-only: the same two views as the web UI. A list of every
 * space with snapshot history, and one space as it was at one snapshot, where
 * a tap on a file saves it to Downloads and a selection saves as one zip.
 * Nothing here writes to the server.
 */

private val WHEN = DateTimeFormatter.ofLocalizedDateTime(FormatStyle.MEDIUM, FormatStyle.SHORT)

internal fun formatWhen(iso: String): String =
    runCatching { OffsetDateTime.parse(iso).atZoneSameInstant(ZoneId.systemDefault()).format(WHEN) }.getOrDefault(iso)

@Composable
private fun SnapshotTopBar(title: String, onBack: () -> Unit, actions: @Composable () -> Unit = {}) {
    Row(
        Modifier.fillMaxWidth().padding(horizontal = 4.dp, vertical = 6.dp).height(48.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        IconButton(onClick = onBack) { Icon(Icons.AutoMirrored.Outlined.ArrowBack, contentDescription = "Back") }
        Text(
            title,
            style = MaterialTheme.typography.titleLarge,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.weight(1f).padding(horizontal = 4.dp),
        )
        actions()
    }
}

@Composable
fun SnapshotsScreen(vm: AppViewModel) {
    val withSnapshots = vm.spaces.filter { it.snapshots }
    Column(Modifier.fillMaxSize()) {
        SnapshotTopBar("Snapshots", onBack = { vm.openFiles() })
        Text(
            "Spaces whose folder is a ZFS dataset. Open one to see it as it was at any snapshot, read-only.",
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(horizontal = 16.dp, vertical = 4.dp),
        )
        if (withSnapshots.isEmpty()) {
            Text("None of your spaces has snapshot history.", Modifier.padding(24.dp), style = MaterialTheme.typography.bodySmall)
        }
        LazyColumn(Modifier.fillMaxSize()) {
            items(withSnapshots, key = { it.id }) { space ->
                val result = vm.snapshotSpaces[space.id]
                val list = result?.getOrNull()
                val openable = !list.isNullOrEmpty()
                Row(
                    Modifier
                        .fillMaxWidth()
                        .clickable(enabled = openable) { vm.openSnapshotSpace(space) }
                        .padding(horizontal = 16.dp, vertical = 12.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Icon(Icons.Outlined.History, contentDescription = null, tint = MaterialTheme.colorScheme.primary)
                    Column(Modifier.weight(1f)) {
                        Text(space.name, style = MaterialTheme.typography.bodyLarge, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        // Unreadable is said, never shown as "no snapshots":
                        // the history exists, the server cannot reach it.
                        val detail = when {
                            result == null -> "Looking for snapshots…"
                            result.isFailure -> result.exceptionOrNull()?.message ?: "Could not list snapshots"
                            list.isNullOrEmpty() -> "No snapshots yet"
                            else -> "${list.size} snapshot${if (list.size == 1) "" else "s"} · newest ${formatWhen(list.first().createdAt)}"
                        }
                        Text(
                            detail,
                            style = MaterialTheme.typography.bodySmall,
                            color = if (result?.isFailure == true) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                    if (result == null) CircularProgressIndicator(Modifier.size(20.dp), strokeWidth = 2.dp)
                }
                HorizontalDivider()
            }
        }
    }
}

@Composable
fun SnapshotBrowseScreen(vm: AppViewModel, space: Space, snapshot: Snapshot?, path: String) {
    var pickerOpen by remember { mutableStateOf(false) }
    Column(Modifier.fillMaxSize()) {
        if (vm.selected.isNotEmpty() && snapshot != null) {
            Row(
                Modifier
                    .fillMaxWidth()
                    .background(MaterialTheme.colorScheme.primaryContainer)
                    .padding(horizontal = 12.dp, vertical = 8.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                IconButton(onClick = vm::clearSelection) { Icon(Icons.Outlined.Close, contentDescription = "Clear selection") }
                Text(
                    "${vm.selected.size} selected",
                    style = MaterialTheme.typography.titleSmall,
                    modifier = Modifier.weight(1f),
                    color = MaterialTheme.colorScheme.onPrimaryContainer,
                )
                IconButton(onClick = { vm.bulkDownloadFromSnapshot(space, snapshot) }) {
                    Icon(Icons.Outlined.Download, contentDescription = "Save to Downloads")
                }
            }
        } else {
            SnapshotTopBar(
                if (path.isEmpty()) space.name else path.substringAfterLast('/'),
                onBack = { vm.snapshotBack() },
            )
        }

        // Where am I: every listing here looks like the live one, so the
        // moment on screen is always named, and is where it is changed.
        Box {
            Row(
                Modifier
                    .fillMaxWidth()
                    .background(MaterialTheme.colorScheme.surfaceVariant)
                    .clickable(enabled = vm.spaceSnapshots.size > 1) { pickerOpen = true }
                    .padding(horizontal = 16.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Icon(Icons.Outlined.Lock, contentDescription = null, modifier = Modifier.size(18.dp))
                Column(Modifier.weight(1f)) {
                    Text(
                        if (snapshot == null) "Finding snapshots…" else "As it was on ${formatWhen(snapshot.createdAt)}",
                        style = MaterialTheme.typography.bodyMedium,
                        fontWeight = FontWeight.SemiBold,
                    )
                    if (snapshot != null) {
                        Text(
                            "Read-only · ${snapshot.name}",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                }
                if (vm.spaceSnapshots.size > 1) Text("Change", color = MaterialTheme.colorScheme.primary, style = MaterialTheme.typography.labelLarge)
            }
            DropdownMenu(expanded = pickerOpen, onDismissRequest = { pickerOpen = false }) {
                vm.spaceSnapshots.forEach { s ->
                    DropdownMenuItem(
                        text = {
                            Column {
                                Text(formatWhen(s.createdAt), fontWeight = if (s == snapshot) FontWeight.SemiBold else FontWeight.Normal)
                                Text(s.name, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                            }
                        },
                        onClick = { pickerOpen = false; vm.openSnapshot(space, s, path) },
                    )
                }
            }
        }

        if (path.isNotEmpty() && snapshot != null) {
            Row(Modifier.padding(horizontal = 8.dp), verticalAlignment = Alignment.CenterVertically) {
                TextButton(onClick = { vm.openSnapshot(space, snapshot, "") }) { Text(space.name, maxLines = 1) }
                val parts = path.split('/')
                parts.forEachIndexed { i, part ->
                    Text("/", color = MaterialTheme.colorScheme.onSurfaceVariant)
                    TextButton(onClick = { vm.openSnapshot(space, snapshot, parts.take(i + 1).joinToString("/")) }) {
                        Text(part, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                }
            }
        }

        if (vm.busy) CircularProgressIndicator(Modifier.padding(16.dp))
        vm.error?.let { Text(it, color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(16.dp)) }
        vm.notice?.let { Text(it, Modifier.padding(horizontal = 16.dp), style = MaterialTheme.typography.bodySmall) }

        if (snapshot != null) {
            LazyColumn(Modifier.fillMaxSize()) {
                items(vm.snapshotEntries, key = { it.path }) { entry ->
                    SnapshotEntryRow(
                        entry,
                        selected = entry.path in vm.selected,
                        onToggleSelect = { vm.toggleSelect(entry.path) },
                        onOpen = {
                            if (entry.isDir) vm.openSnapshot(space, snapshot, entry.path)
                            else vm.downloadFromSnapshot(space, snapshot, entry)
                        },
                        onDownload = { vm.downloadFromSnapshot(space, snapshot, entry) },
                    )
                }
                if (vm.snapshotEntries.isEmpty() && !vm.busy && vm.error == null) {
                    item { Text("This folder was empty in this snapshot", Modifier.padding(24.dp), style = MaterialTheme.typography.bodySmall) }
                }
            }
        }
    }
}

@Composable
private fun SnapshotEntryRow(
    entry: Entry,
    selected: Boolean,
    onToggleSelect: () -> Unit,
    onOpen: () -> Unit,
    onDownload: () -> Unit,
) {
    Row(
        Modifier
            .fillMaxWidth()
            .background(if (selected) MaterialTheme.colorScheme.primaryContainer.copy(alpha = 0.35f) else Color.Transparent)
            .clickable(onClick = onOpen)
            .padding(horizontal = 8.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        Checkbox(checked = selected, onCheckedChange = { onToggleSelect() })
        Icon(
            if (entry.isDir) Icons.Outlined.Folder else Icons.AutoMirrored.Outlined.InsertDriveFile,
            contentDescription = null,
            tint = if (entry.isDir) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.size(28.dp),
        )
        Column(Modifier.weight(1f)) {
            Text(entry.name, style = MaterialTheme.typography.bodyLarge, maxLines = 1, overflow = TextOverflow.Ellipsis)
            Text(
                if (entry.isDir) "Folder" else "${humanSize(entry.size)} · ${formatWhen(entry.modTime)}",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        if (!entry.isDir) {
            IconButton(onClick = onDownload) {
                Icon(Icons.Outlined.Download, contentDescription = "Save ${entry.name} to Downloads")
            }
        }
    }
}
