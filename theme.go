package main

import (
	"runtime"

	"github.com/egoist/mygo/ui"
)

// soap-go's palette. It starts from MyGo's built-in themes (so every widget
// keeps the colors it expects) and restyles the surfaces, borders and accent
// into a calm slate/indigo look.
func newDarkTheme() *ui.Theme {
	t := ui.DarkTheme()
	t.Background = ui.Hex("#0b0e14")

	t.Surface = ui.Hex("#11151e")
	t.SurfaceHover = ui.Hex("#1a2030")
	t.SurfacePressed = ui.Hex("#232b3d")
	t.Border = ui.Hex("#202836")

	t.Text = ui.Hex("#e8ecf4")
	t.TextMuted = ui.Hex("#8993a7")

	t.Accent = ui.Hex("#6366f1")
	t.AccentHover = ui.Hex("#7c82f5")
	t.AccentPressed = ui.Hex("#4f46e5")
	t.AccentText = ui.Hex("#ffffff")
	t.InactiveAccent = ui.Hex("#3b4256")

	t.Danger = ui.Hex("#f87171")
	t.Warning = ui.Hex("#fbbf24")
	t.Success = ui.Hex("#34d399")
	t.Selection = ui.Hex("#4f46e5")
	t.Scrollbar = ui.Hex("#2a3344")

	// One rounding and one spacing unit for every control, so panels, buttons
	// and inputs share the same rhythm.
	t.Radius = 8
	t.Spacing = 4
	return t
}

// accentPreset is one theme color the settings dialog offers: a display name
// and the hex color it uses in both the light and the dark theme.
type accentPreset struct {
	Name  string
	Color string
}

// accentPresets are the theme colors, in the order the settings dialog shows
// them. The first is the default.
var accentPresets = []accentPreset{
	{"紫", "#6366f1"},
	{"蓝", "#3b82f6"},
	{"青", "#06b6d4"},
	{"绿", "#10b981"},
	{"橙", "#f97316"},
	{"玫红", "#ec4899"},
	{"红", "#ef4444"},
	{"灰蓝", "#64748b"},
}

// defaultAccent is the theme color used until the user picks another. It is
// the same purple as the first preset, so that preset always shows as the
// active swatch.
const defaultAccent = "#6366f1"

// normalizeAccent keeps only a known preset, so a hand-edited ui-state.json
// cannot make ui.Hex panic, and an empty string means the theme's default.
func normalizeAccent(choice string) string {
	for _, p := range accentPresets {
		if p.Color == choice {
			return choice
		}
	}
	return ""
}

// accentHex resolves the user's choice (or the default) to a color.
func accentHex(choice string) string {
	if normalizeAccent(choice) != "" {
		return choice
	}
	return defaultAccent
}

// contrastText returns near-black or white, whichever reads better on c.
func contrastText(c ui.Color) ui.Color {
	l := 0.2126*float32(c.R) + 0.7152*float32(c.G) + 0.0722*float32(c.B)
	if l > 150 {
		return ui.Hex("#111827")
	}
	return ui.Hex("#ffffff")
}

// applyAccent repaints the accent-dependent fields of a theme from one base
// color, so the whole app (POST tags, primary buttons, splitters, focus rings)
// follows the picked theme color. It runs every frame from one base hex, so a
// change or a reset never leaves a stale hover/pressed shade behind.
func applyAccent(t *ui.Theme, hex string) {
	accent := ui.Hex(hex)
	t.Accent = accent
	t.AccentHover = accent.Mix(ui.Hex("#ffffff"), 0.16)
	t.AccentPressed = accent.Mix(ui.Hex("#000000"), 0.16)
	t.AccentText = contrastText(accent)
	// The inactive variant fades toward the canvas, and the selection is a
	// light tint of the accent over it.
	t.InactiveAccent = accent.Mix(t.Background, 0.65)
	t.Selection = accent.Mix(t.Background, 0.8)
}

func newLightTheme() *ui.Theme {
	t := ui.LightTheme()
	// The workbench background matches the sidebar's surface: the user wants
	// one white canvas on the right, not a slightly grey page beside a white
	// sidebar.
	t.Background = ui.Hex("#ffffff")

	t.Surface = ui.Hex("#ffffff")
	t.SurfaceHover = ui.Hex("#eef1f7")
	t.SurfacePressed = ui.Hex("#e3e8f1")
	t.Border = ui.Hex("#e1e6ef")

	t.Text = ui.Hex("#171c27")
	t.TextMuted = ui.Hex("#5a6579")

	t.Accent = ui.Hex("#5b5ef0")
	t.AccentHover = ui.Hex("#7175f5")
	t.AccentPressed = ui.Hex("#4348d6")
	t.AccentText = ui.Hex("#ffffff")
	t.InactiveAccent = ui.Hex("#c4c9d6")

	t.Danger = ui.Hex("#dc2626")
	t.Warning = ui.Hex("#d97706")
	t.Success = ui.Hex("#16a34a")
	t.Selection = ui.Hex("#dfe1ff")
	t.Scrollbar = ui.Hex("#cdd3df")

	t.Radius = 8
	t.Spacing = 4
	return t
}

func (a *app) theme() *ui.Theme {
	th := a.lightTheme
	if a.dark {
		th = a.darkTheme
	}
	// Apply the user's interface font ("" is the system's) and size. The size
	// also becomes Context's default text size, and the explicit sizes written
	// in the view are scaled by us() to match it.
	th.Font = fontFamily(a.uiFontChoice)
	if a.uiFontSize > 0 {
		th.FontSize = float32(a.uiFontSize)
	}
	// The accent covers POST tags, primary buttons, splitters and focus rings,
	// so one pick repaints the whole chrome.
	applyAccent(th, accentHex(a.accent))
	return th
}

// uiBaseFontSize is the theme's default text size on this platform: the size
// the view's explicit FontSize literals were written against, so us() leaves
// them unchanged at the default setting.
func uiBaseFontSize() float64 {
	if runtime.GOOS == "darwin" {
		return 13
	}
	return 14
}

// us scales a font size written in the view by the user's interface font-size
// setting, so every label grows or shrinks in proportion. At the default the
// base is returned unchanged.
func (a *app) us(base float32) float32 {
	size := a.uiFontSize
	if size <= 0 {
		size = uiBaseFontSize()
	}
	return base * float32(size/uiBaseFontSize())
}

// syncEditorFont applies the editor font (a "" family is the system's
// monospaced font) and size to the request and response editors. It runs each
// frame so a change in the settings dialog shows at once.
func (a *app) syncEditorFont() {
	f := ui.Font{Family: fontFamily(a.editorFontChoice)}
	if a.editorFontSize > 0 {
		f.Size = float32(a.editorFontSize)
	}
	if a.xmlEd != nil {
		a.xmlEd.Font = f
	}
	if a.respEd != nil {
		a.respEd.Font = f
	}
}

// resetFontSettings restores the interface and editor fonts to their defaults.
func (a *app) resetFontSettings() {
	a.uiFontChoice = systemFontLabel
	a.uiFontSize = uiBaseFontSize()
	a.editorFontChoice = systemFontLabel
	a.editorFontSize = 13
}

// systemFontLabel is the dropdown choice that means the system's own font.
const systemFontLabel = "系统默认"

// uiFontOptions and editorFontOptions are the families the settings dialog
// offers; the first choice is the system's own font. They differ per platform
// because each OS ships its own common typefaces (PingFang on macOS, Segoe UI
// on Windows), so the list only names fonts the user actually has.
var uiFontOptions, editorFontOptions []string

func init() {
	if runtime.GOOS == "darwin" {
		uiFontOptions = []string{
			systemFontLabel, "PingFang SC", "Helvetica Neue", "Helvetica", "Hiragino Sans GB", "Songti SC", "Arial",
		}
		editorFontOptions = []string{
			systemFontLabel, "SF Mono", "Menlo", "Monaco", "JetBrains Mono", "Fira Code", "Courier New",
		}
	} else {
		uiFontOptions = []string{
			systemFontLabel, "Segoe UI", "Microsoft YaHei UI", "微软雅黑", "Arial", "Tahoma", "Verdana",
		}
		editorFontOptions = []string{
			systemFontLabel, "Cascadia Code", "Consolas", "JetBrains Mono", "Fira Code", "Courier New", "Source Code Pro",
		}
	}
}

// fontFamily maps a dropdown choice to a theme font family; "" is the
// system's.
func fontFamily(choice string) string {
	if choice == "" || choice == systemFontLabel {
		return ""
	}
	return choice
}

// normalizeFontChoice maps a stored family back to a dropdown choice from the
// given options. A family those options do not offer—for example one saved on
// another OS—maps to the system font, so the dropdown never shows a blank
// entry.
func normalizeFontChoice(family string, options []string) string {
	if family == "" {
		return systemFontLabel
	}
	for _, f := range options {
		if f == family {
			return family
		}
	}
	return systemFontLabel
}

// setDark switches the theme and persists the choice; both the top bar toggle
// and the settings dialog use it.
func (a *app) setDark(dark bool) {
	if a.dark == dark {
		return
	}
	a.dark = dark
	a.applyWindowButtons()
	a.saveUIState()
}

// setAccent picks the theme color and persists it. An empty string restores
// the current theme's default accent.
func (a *app) setAccent(hex string) {
	if hex != "" && normalizeAccent(hex) == "" {
		return
	}
	if a.accent == hex {
		return
	}
	a.accent = hex
	a.saveUIState()
}
