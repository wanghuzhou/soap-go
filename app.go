package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"soapgo/internal/fileutil"
	"soapgo/internal/model"
	"soapgo/internal/queryparams"
	"soapgo/internal/store"
	"soapgo/internal/updatecheck"
	"soapgo/internal/workspace"
)

// appVersion lives in version.go: it defaults to the embedded mygo.json version
// and can be overridden from the git tag at release time.

// headerRow is one editable request header override.
type headerRow struct {
	Name  string
	Value string
}

// queryRow is one editable query-string parameter. The rows are derived from
// and written back to the endpoint URL, so they need no separate persistence.
type queryRow = queryparams.Row

// bodyField is one editable name/value pair of a urlencoded or multipart body.
// Type is "" or "text" for a text value, and "file" when Value names a file to
// upload (multipart only).
type bodyField struct {
	Name  string
	Value string
	Type  string
}

// authForm is the request form's authentication: the same fields as
// model.AuthSettings plus the "none" type the UI shows for no auth.
type authForm struct {
	Type     string // "none", "basic" or "bearer"
	Enabled  bool
	Username string
	Password string
	Token    string
	Prefix   string
}

// modelAuth converts the form to what the store persists; "none" is nil.
func (f authForm) modelAuth() *model.AuthSettings {
	if f.Type != "basic" && f.Type != "bearer" {
		return nil
	}
	prefix := f.Prefix
	if f.Type == "bearer" && strings.TrimSpace(prefix) == "" {
		prefix = "Bearer"
	}
	return &model.AuthSettings{
		Type: f.Type, Enabled: f.Enabled,
		Username: f.Username, Password: f.Password,
		Token: f.Token, Prefix: prefix,
	}
}

// authFormOf loads a stored call's auth into the form, defaulting the type to
// "none" and the Bearer prefix to "Bearer".
func authFormOf(a *model.AuthSettings) authForm {
	f := authForm{Type: "none", Enabled: true}
	if a == nil {
		return f
	}
	if a.Type == "basic" || a.Type == "bearer" {
		f.Type = a.Type
	}
	f.Enabled = a.Enabled
	f.Username, f.Password = a.Username, a.Password
	f.Token, f.Prefix = a.Token, a.Prefix
	if f.Type == "bearer" && strings.TrimSpace(f.Prefix) == "" {
		f.Prefix = "Bearer"
	}
	return f
}

// setAuthType switches the authentication type. Picking Basic or Bearer turns
// it on and defaults the Bearer scheme word; picking 无认证 carries no header.
func (a *app) setAuthType(kind string) {
	if kind != "basic" && kind != "bearer" {
		kind = "none"
	}
	if a.auth.Type == kind {
		return
	}
	a.auth.Type = kind
	if kind != "none" {
		a.auth.Enabled = true
		if kind == "bearer" && strings.TrimSpace(a.auth.Prefix) == "" {
			a.auth.Prefix = "Bearer"
		}
	}
	a.showAuthSecret = false
}

// formValues is the editable part of a request form: exactly the fields a tab's
// draft copies on a switch and the values the dirty check compares.
type formValues struct {
	endpoint, action, timeout    string
	method, contentType, reqKind string
	bodyType, bodyFile           string
	queryRows                    []queryRow
	bodyFields                   []bodyField
	headers                      []headerRow
	auth                         authForm
}

// savedValues is a form as it was last saved. The fields keep their "saved"
// prefix so they can sit beside the live ones in app and callDraft without a
// name clash.
type savedValues struct {
	savedSnapshot, savedAction    string
	savedTimeout, savedEndpoint   string
	savedMethod, savedContentType string
	savedBodyType, savedBodyFile  string
	savedBodyFields               []bodyField
	savedHeaders                  []headerRow
	savedAuth                     authForm
}

// callDraft is one open tab's editable request form and the values it was last
// saved with. Keeping a draft per tab means switching tabs keeps unsaved edits,
// and the tab still knows whether it differs from what is stored. body is the
// request body text, which lives in the editor while the tab is active.
type callDraft struct {
	formValues
	savedValues
	body string
}

// uiState is the part of the UI kept between runs: the theme, split layout and
// open tabs, persisted beside the workspace.
type uiState struct {
	Dark      bool    `json:"dark"`
	SplitSide int     `json:"splitSide"`
	SideW     float32 `json:"sideW"`
	SplitV    float32 `json:"splitV"`
	SplitH    float32 `json:"splitH"`
	// Font preferences: the family ("" is the system's) and the size in DIPs,
	// kept separately for the interface and for the code editor.
	UIFont         string  `json:"uiFont,omitempty"`
	UIFontSize     float64 `json:"uiFontSize,omitempty"`
	EditorFont     string  `json:"editorFont,omitempty"`
	EditorFontSize float64 `json:"editorFontSize,omitempty"`
	// Accent is the picked theme color, or "" for the theme's default.
	Accent string `json:"accent,omitempty"`
	// Tabs are the request tabs left open, as "pid/sid/oid/cid" keys joined by
	// newlines, and ActiveTab the index of the one shown; TabsSaved tells an
	// empty tab set (the user closed everything) from a state never saved.
	Tabs      string `json:"tabs,omitempty"`
	ActiveTab int    `json:"activeTab,omitempty"`
	TabsSaved bool   `json:"tabsSaved,omitempty"`
	// MaxTabs is the tab-count limit; 0 in a file written before the setting
	// existed means the default applies.
	MaxTabs int `json:"maxTabs,omitempty"`
	// Update preferences. NoAutoUpdateCheck keeps the startup check off; naming
	// it negatively means a file written before the setting existed (absent =
	// false) still checks, so existing users get the new behaviour.
	NoAutoUpdateCheck bool   `json:"noAutoUpdateCheck,omitempty"`
	UpdateSource      string `json:"updateSource,omitempty"`
	// LastUpdateCheck is when the last automatic check ran, in Unix seconds.
	LastUpdateCheck int64 `json:"lastUpdateCheck,omitempty"`
}

// The tab-count limit: opening a tab past it closes the earliest opened one
// that has no unsaved edits.
const (
	defaultTabLimit = 20
	minTabLimit     = 5
	maxTabLimit     = 100
)

// app is the whole application state; the view is a function of it.
type app struct {
	win *mygo.Window

	reg  *workspace.Registry
	st   *store.Store
	info workspace.Info

	dark       bool
	darkTheme  *ui.Theme
	lightTheme *ui.Theme
	// accent is the picked theme color ("" for the theme's default).
	accent string

	sideW     float32
	splitV    float32
	splitH    float32
	splitSide int // 0 上下, 1 左右

	projects []model.Project

	// projectPage shows the selected project's overview page in the main area
	// instead of the active request tab; hostInput is its host draft.
	projectPage bool
	hostInput   string

	// Selection.
	pid, sid, oid, cid string
	// selGroup is the selected folder id in the native tree ("" when the
	// selection is a project, service, operation or call).
	selGroup string
	// newGroupParent is the parent a pending 新建目录 dialog will create under.
	newGroupParent string

	// Current request form: the editable values and the values last saved, which
	// the dirty check compares. Embedded so the rest of the app keeps writing
	// a.endpoint, a.savedAction and the like.
	formValues
	savedValues
	// reqDescription is the selected request's notes (carried over from an
	// OpenAPI import), shown read-only in the 设置 tab.
	reqDescription string
	// querySrc is the endpoint the query rows were parsed from, so an edit in
	// the URL bar is noticed and re-parsed instead of being overwritten.
	querySrc string
	// showAuthSecret reveals the auth password/token for as long as the
	// authentication page stays open.
	showAuthSecret bool
	projHeaders    []model.Header
	xmlEd          *editor.State
	respEd         *editor.State
	reqSection     int
	timeoutRef     ui.Ref
	// reqLangKey is the kind/body-type/content-type the request editor's
	// syntax highlighting was last set for, so it only re-resolves when one
	// of them changes rather than every frame.
	reqLangKey string
	// binCache* keep the last binary body read, keyed by path, size and
	// modification time, so switching to the 请求 response tab does not re-read
	// a large file every time.
	binCachePath string
	binCacheSize int64
	binCacheMod  time.Time
	binCacheData string

	// Response.
	hasResp    bool
	resp       model.SendResponse
	respTab    int
	sending    bool
	sendCancel context.CancelFunc

	// Tabs of open calls, keyed "pid/sid/oid/cid", and their unsaved drafts.
	tabs   []string
	active int
	drafts map[string]*callDraft
	// sentPreviews holds the exact request text sent for each tab, so the
	// 请求 tab shows what was sent rather than whatever the form holds later.
	sentPreviews map[string]string
	// maxTabs is the tab-count limit set in the settings dialog.
	maxTabs int
	// maxTabsText is the manual input for that limit, kept as text so a
	// half-typed value is not clamped mid-edit.
	maxTabsText string
	// tabScroll keeps the horizontal scroll position of the tab strip, so a
	// wheel over the tabs moves them sideways and a new tab scrolls into view.
	tabScroll ui.ScrollState
	// revealTab asks the tab strip to scroll the active tab into view on the
	// next frame, set whenever the editor switches tabs (a tree click on an
	// already open request, Ctrl+Tab, and so on).
	revealTab bool
	// pendingTabs is the tab state loaded from disk before the projects are
	// read, restored once they are; pendingTabsSaved tells whether it was set.
	pendingTabs      []string
	pendingActive    int
	pendingTabsSaved bool
	// quitting is set once the user confirmed quitting with unsaved edits, so
	// the quit and window-close guards let the next attempt through.
	quitting bool

	// Tree.
	expanded  map[string]bool
	search    string
	searchRef ui.Ref

	// Inline rename in the tree: the node id being edited and its draft name.
	renamingID    string
	renameInput   string
	renameFocused bool
	renameRef     ui.Ref

	// Dialogs.
	importOpen     bool
	importKind     int // 0 chooser, 1 soapUI, 2 WSDL file, 3 WSDL URL
	importURL      string
	importProxySel string
	// importing is set while a WSDL URL import downloads in the background, so
	// the dialog can show progress and refuse a second start.
	importing      bool
	importErr      string
	exportOpen     bool
	keepProxy      bool
	newProjectOpen bool
	treeModalOpen  bool
	treeModalKind  int // 1 add service, 2 add operation
	confirmOpen    bool
	confirmText    string
	confirmLabel   string
	confirmAction  func()
	// confirmAltLabel / confirmAltAction are the optional second action of the
	// confirmation dialog (e.g. "save all" beside "quit").
	confirmAltLabel  string
	confirmAltAction func()
	// Bulk edit of the multipart / urlencoded field rows, as text.
	bulkOpen     bool
	bulkText     string
	wsOpen       bool
	wsKind       int // 0 create, 1 rename, 2 import
	wsImportPath string
	nameInput    string

	// Settings dialog: the section shown, the search filter, and the font
	// preferences (a choice is "系统默认" or a family name).
	settingsOpen     bool
	settingsSection  int
	settingsQuery    string
	uiFontChoice     string
	uiFontSize       float64
	editorFontChoice string
	editorFontSize   float64

	// Update check. autoCheck controls the startup check, updateSource is an
	// optional latest.json URL (empty means GitHub Releases) and lastUpdateAt
	// throttles automatic checks. The rest drives the About panel and the
	// new-version modal.
	autoCheck      bool
	updateSource   string
	lastUpdateAt   time.Time
	updateChecking bool
	updateErr      string
	updateChecked  bool
	updateResult   updatecheck.Result
	updateOpen     bool

	// Editor preferences.
	maskSecrets bool

	// Proxy form.
	proxyModeSel, proxyTypeSel, proxyHost, proxyUser, proxyPass string
	proxyPort                                                   string

	statusMsg string
	// statusAt is when statusMsg was set, and statusHold keeps it on screen
	// until replaced (for long-running actions such as sending).
	statusAt   time.Time
	statusHold bool
	errMsg     string

	uiPath     string
	savedUI    uiState
	lastUISave time.Time
}

func newApp(reg *workspace.Registry) *app {
	st, info := reg.Active()
	a := &app{
		reg:        reg,
		st:         st,
		info:       info,
		dark:       true,
		darkTheme:  newDarkTheme(),
		lightTheme: newLightTheme(),
		sideW:      272,
		splitV:     60,
		splitH:     62,
		splitSide:  0,
		formValues: formValues{
			timeout: "60", method: "POST", reqKind: model.KindHTTP,
			bodyType: model.BodyNone, auth: authForm{Type: "none", Enabled: true},
		},
		savedValues:      savedValues{savedAuth: authForm{Type: "none", Enabled: true}},
		xmlEd:            newXMLState("", false),
		respEd:           newXMLState("", true),
		expanded:         map[string]bool{},
		drafts:           map[string]*callDraft{},
		sentPreviews:     map[string]string{},
		proxyModeSel:     "系统代理",
		proxyTypeSel:     "HTTP",
		importProxySel:   "直连（默认）",
		maskSecrets:      true,
		uiFontChoice:     systemFontLabel,
		uiFontSize:       uiBaseFontSize(),
		editorFontChoice: systemFontLabel,
		editorFontSize:   13,
		maxTabs:          defaultTabLimit,
		maxTabsText:      strconv.Itoa(defaultTabLimit),
		autoCheck:        true,
	}
	a.uiPath = filepath.Join(reg.DataDir(), "ui-state.json")
	a.loadUIState()
	a.reload()
	if !a.restoreTabs() {
		a.openFirstCall()
	}
	return a
}

func (a *app) currentUI() uiState {
	var last int64
	if !a.lastUpdateAt.IsZero() {
		last = a.lastUpdateAt.Unix()
	}
	return uiState{
		Dark: a.dark, SplitSide: a.splitSide, SideW: a.sideW, SplitV: a.splitV, SplitH: a.splitH,
		UIFont: a.uiFontChoice, UIFontSize: a.uiFontSize,
		EditorFont: a.editorFontChoice, EditorFontSize: a.editorFontSize,
		Accent:    a.accent,
		Tabs:      strings.Join(a.tabs, "\n"),
		ActiveTab: a.active,
		TabsSaved: true,
		MaxTabs:   a.maxTabs,

		NoAutoUpdateCheck: !a.autoCheck,
		UpdateSource:      a.updateSource,
		LastUpdateCheck:   last,
	}
}

func (a *app) loadUIState() {
	data, err := os.ReadFile(a.uiPath)
	if err == nil {
		var st uiState
		if json.Unmarshal(fileutil.StripBOM(data), &st) == nil {
			a.dark = st.Dark
			a.splitSide = st.SplitSide
			if st.SideW > 100 {
				a.sideW = st.SideW
			}
			if st.SplitV > 5 && st.SplitV < 95 {
				a.splitV = st.SplitV
			}
			if st.SplitH > 5 && st.SplitH < 95 {
				a.splitH = st.SplitH
			}
			a.uiFontChoice = normalizeFontChoice(st.UIFont, uiFontOptions)
			if st.UIFontSize > 0 {
				a.uiFontSize = st.UIFontSize
			}
			a.editorFontChoice = normalizeFontChoice(st.EditorFont, editorFontOptions)
			if st.EditorFontSize > 0 {
				a.editorFontSize = st.EditorFontSize
			}
			a.accent = normalizeAccent(st.Accent)
			if st.MaxTabs >= minTabLimit && st.MaxTabs <= maxTabLimit {
				a.maxTabs = st.MaxTabs
			}
			a.maxTabsText = strconv.Itoa(a.maxTabs)
			a.autoCheck = !st.NoAutoUpdateCheck
			a.updateSource = strings.TrimSpace(st.UpdateSource)
			if st.LastUpdateCheck > 0 {
				a.lastUpdateAt = time.Unix(st.LastUpdateCheck, 0)
			}
			a.pendingTabsSaved = st.TabsSaved
			a.pendingActive = st.ActiveTab
			for _, k := range strings.Split(st.Tabs, "\n") {
				if k = strings.TrimSpace(k); k != "" {
					a.pendingTabs = append(a.pendingTabs, k)
				}
			}
		}
	}
	a.savedUI = a.currentUI()
}

// saveUIState persists the UI state, through a temp file and a rename so an
// interrupted write cannot leave a half file behind.
func (a *app) saveUIState() {
	st := a.currentUI()
	if st == a.savedUI {
		return
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	if fileutil.WriteAtomic(a.uiPath, data, 0o644) == nil {
		a.savedUI = st
	}
}

// maybeSaveUIState persists split sizes changed by dragging, at most about
// once a second so a drag does not write the file every frame.
func (a *app) maybeSaveUIState() {
	if a.currentUI() == a.savedUI {
		return
	}
	if time.Since(a.lastUISave) < 800*time.Millisecond {
		return
	}
	a.lastUISave = time.Now()
	a.saveUIState()
}

// reload re-reads the active workspace's projects.
func (a *app) reload() {
	a.projects = a.st.List()
}

// isDirty reports whether the editor holds changes not yet saved.
func (a *app) isDirty() bool { return a.currentDirty() }

// formDirty reports whether live differs from the values saved for it. body is
// the request body: the editor's text for the live form, the draft's copy for a
// stored tab.
func formDirty(live formValues, saved savedValues, body string) bool {
	if body != saved.savedSnapshot ||
		live.timeout != saved.savedTimeout ||
		live.action != saved.savedAction ||
		live.endpoint != saved.savedEndpoint ||
		live.method != saved.savedMethod ||
		live.contentType != saved.savedContentType ||
		live.bodyType != saved.savedBodyType ||
		live.bodyFile != saved.savedBodyFile {
		return true
	}
	if !slices.Equal(live.bodyFields, saved.savedBodyFields) {
		return true
	}
	if live.auth != saved.savedAuth {
		return true
	}
	return !slices.Equal(live.headers, saved.savedHeaders)
}

// currentDirty compares the live editor to the active tab's saved values.
func (a *app) currentDirty() bool {
	if a.activeTabKey() == "" {
		return false
	}
	return formDirty(a.formValues, a.savedValues, a.xmlEd.Buffer.String())
}

// draftDirty reports whether a stored tab draft differs from its saved values.
func draftDirty(d *callDraft) bool {
	if d == nil {
		return false
	}
	return formDirty(d.formValues, d.savedValues, d.body)
}

// dirtyKey reports whether a tab holds unsaved changes.
func (a *app) dirtyKey(key string) bool {
	if key == a.activeTabKey() {
		return a.currentDirty()
	}
	return draftDirty(a.drafts[key])
}

// statusTTL is how long a transient status message stays in the status bar.
const statusTTL = 4 * time.Second

// setStatus shows a transient message in the status bar; it clears itself after
// statusTTL instead of staying there for the rest of the session.
func (a *app) setStatus(msg string) {
	a.statusMsg, a.statusAt, a.statusHold = msg, time.Now(), false
}

// setStickyStatus shows a message that stays until replaced, for long-running
// actions whose progress should not vanish.
func (a *app) setStickyStatus(msg string) {
	a.statusMsg, a.statusAt, a.statusHold = msg, time.Now(), true
}

// askConfirm opens the confirmation dialog, whose commit button says label,
// and runs fn if the user agrees.
func (a *app) askConfirm(text, label string, fn func()) {
	a.askConfirmAlt(text, label, fn, "", nil)
}

// askConfirmAlt is askConfirm with a second, optional action shown beside the
// main one (as quit's "save all" next to "quit"), so a dialog can offer two
// ways out of the same decision.
func (a *app) askConfirmAlt(text, label string, fn func(), altLabel string, altFn func()) {
	a.confirmText = text
	a.confirmLabel = label
	a.confirmAction = fn
	a.confirmAltLabel = altLabel
	a.confirmAltAction = altFn
	a.confirmOpen = true
}

// emptyWorkbench reports whether nothing is open to edit: no tab, no selection,
// no response and no body, as a fresh start or after closing every tab.
func (a *app) emptyWorkbench() bool {
	return len(a.tabs) == 0 && a.pid == "" && a.cid == "" && a.selGroup == "" &&
		!a.hasResp && !a.sending && strings.TrimSpace(a.xmlEd.Buffer.String()) == ""
}

// hasUnsavedTabs reports whether any open tab holds unsaved changes.
func (a *app) hasUnsavedTabs() bool {
	for _, key := range a.tabs {
		if a.dirtyKey(key) {
			return true
		}
	}
	return false
}

// unsavedTabsNote names how many open tabs would lose edits if the workspace
// changes, or "" when every tab is saved. The workspace dialogs use it so edits
// to a tab other than the active one are never lost without a warning.
func (a *app) unsavedTabsNote(verb string) string {
	n := 0
	for _, key := range a.tabs {
		if a.dirtyKey(key) {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("有 %d 个标签有未保存的修改，%s会丢失这些修改。", n, verb)
}

// askQuit confirms quitting when a tab holds unsaved edits, offering to save
// every changed tab first.
func (a *app) askQuit() {
	a.askConfirmAlt(
		"有未保存的请求修改。可以全部保存后再退出，或直接退出丢弃这些修改。",
		"全部保存并退出",
		func() { a.saveAllAndQuit() },
		"退出",
		func() {
			a.quitting = true
			mygo.App.Quit()
		},
	)
}

// saveAllTabs saves every tab with unsaved edits. It reports false and leaves
// errMsg set when a save fails, so the quit is aborted instead of losing data.
func (a *app) saveAllTabs() bool {
	for _, key := range append([]string(nil), a.tabs...) {
		if !a.hasTabKey(key) || !a.dirtyKey(key) {
			continue
		}
		if a.activeTabKey() != key {
			pid, sid, oid, cid := splitKey(key)
			a.openCall(pid, sid, oid, cid)
		}
		a.errMsg = ""
		a.saveCall()
		if a.errMsg != "" {
			return false
		}
		// The tab's draft still holds the pre-save values; refresh it so the
		// tab reads as clean afterwards.
		a.drafts[key] = a.captureDraft()
	}
	return true
}

// saveAllAndQuit saves every changed tab, then quits. A failed save keeps the
// app open with the error instead of dropping the changes.
func (a *app) saveAllAndQuit() {
	if !a.saveAllTabs() {
		if a.errMsg == "" {
			a.errMsg = "保存失败，已取消退出"
		}
		return
	}
	a.quitting = true
	mygo.App.Quit()
}

// ---- helpers ----

// parseTimeout reads the seconds field and returns the timeout in milliseconds,
// clamped to the model's bounds.
func parseTimeout(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n <= 0 {
		return model.DefaultTimeoutMS
	}
	return model.ClampTimeout(n * 1000)
}

// formatTimeout renders a millisecond timeout as whole seconds for the editor.
func formatTimeout(ms int) string {
	return strconv.Itoa(model.ClampTimeout(ms) / 1000)
}

func headersFromRows(rows []headerRow) []model.Header {
	out := make([]model.Header, 0, len(rows))
	for _, r := range rows {
		if strings.TrimSpace(r.Name) == "" {
			continue
		}
		out = append(out, model.Header{Name: r.Name, Value: r.Value})
	}
	return out
}

func humanSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
