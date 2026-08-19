package xyz.lagoland.dormer.ui

import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color

private val LightColors = lightColorScheme(
    primary = Color(0xFF2563C7),
    onPrimary = Color.White,
    primaryContainer = Color(0xFFE7F0FF),
    onPrimaryContainer = Color(0xFF17202A),
    background = Color(0xFFF8FAFC),
    onBackground = Color(0xFF17202A),
    surface = Color(0xFFFFFFFF),
    onSurface = Color(0xFF17202A),
    surfaceVariant = Color(0xFFF1F5F9),
    onSurfaceVariant = Color(0xFF526170),
    outline = Color(0xFF83909D),
    outlineVariant = Color(0xFFDCE3EA),
    error = Color(0xFFB42318),
)

private val DarkColors = darkColorScheme(
    primary = Color(0xFF6EA0FF),
    onPrimary = Color(0xFF0F141A),
    primaryContainer = Color(0xFF18365D),
    onPrimaryContainer = Color(0xFFEDF2F7),
    background = Color(0xFF0F141A),
    onBackground = Color(0xFFEDF2F7),
    surface = Color(0xFF171D24),
    onSurface = Color(0xFFEDF2F7),
    surfaceVariant = Color(0xFF252E38),
    onSurfaceVariant = Color(0xFFAAB6C2),
    outline = Color(0xFF73808C),
    outlineVariant = Color(0xFF34404C),
    error = Color(0xFFFF7B72),
)

@Composable
fun DormerTheme(content: @Composable () -> Unit) {
    MaterialTheme(
        colorScheme = if (isSystemInDarkTheme()) DarkColors else LightColors,
        content = content,
    )
}
