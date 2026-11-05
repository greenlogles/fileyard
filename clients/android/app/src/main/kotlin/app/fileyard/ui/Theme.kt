package app.fileyard.ui

import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color

private val LightColors = lightColorScheme(
    primary = Color(0xFF167D77),
    onPrimary = Color.White,
    primaryContainer = Color(0xFFDDEAE6),
    onPrimaryContainer = Color(0xFF182A2B),
    background = Color(0xFFF6F8F6),
    onBackground = Color(0xFF182A2B),
    surface = Color(0xFFFFFFFF),
    onSurface = Color(0xFF182A2B),
    surfaceVariant = Color(0xFFEDF3F0),
    onSurfaceVariant = Color(0xFF4A5F5F),
    outline = Color(0xFF7A8F8C),
    outlineVariant = Color(0xFFD3E0DB),
    error = Color(0xFFB42318),
    secondaryContainer = Color(0xFFDDEAE6),
    onSecondaryContainer = Color(0xFF182A2B),
    tertiaryContainer = Color(0xFFDDEAE6),
    onTertiaryContainer = Color(0xFF182A2B),
    surfaceContainerLowest = Color(0xFFFFFFFF),
    surfaceContainerLow = Color(0xFFF6F8F6),
    surfaceContainer = Color(0xFFEDF3F0),
    surfaceContainerHigh = Color(0xFFE6EEEA),
    surfaceContainerHighest = Color(0xFFDDEAE6),
)

private val DarkColors = darkColorScheme(
    primary = Color(0xFF5ED0C0),
    onPrimary = Color(0xFF0F1C1D),
    primaryContainer = Color(0xFF1F4A49),
    onPrimaryContainer = Color(0xFFE8F0ED),
    background = Color(0xFF132122),
    onBackground = Color(0xFFE8F0ED),
    surface = Color(0xFF1C3031),
    onSurface = Color(0xFFE8F0ED),
    surfaceVariant = Color(0xFF284143),
    onSurfaceVariant = Color(0xFFA9BDB9),
    outline = Color(0xFF7F9792),
    outlineVariant = Color(0xFF2E4647),
    error = Color(0xFFFF7B72),
    secondaryContainer = Color(0xFF1F4A49),
    onSecondaryContainer = Color(0xFFE8F0ED),
    tertiaryContainer = Color(0xFF1F4A49),
    onTertiaryContainer = Color(0xFFE8F0ED),
    surfaceContainerLowest = Color(0xFF0F1C1D),
    surfaceContainerLow = Color(0xFF172829),
    surfaceContainer = Color(0xFF1C3031),
    surfaceContainerHigh = Color(0xFF213739),
    surfaceContainerHighest = Color(0xFF284143),
)

@Composable
fun FileYardTheme(content: @Composable () -> Unit) {
    MaterialTheme(
        colorScheme = if (isSystemInDarkTheme()) DarkColors else LightColors,
        content = content,
    )
}
