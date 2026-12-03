package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui/editor"

	"soapgo/internal/model"
	"soapgo/internal/queryparams"
)

// newXMLState builds a code editor state with XML highlighting.
func newXMLState(text string, readOnly bool) *editor.State {
	buf := editor.NewBuffer(text)
	buf.SetLanguage(editor.LanguageForText("request.xml", text))
	return &editor.State{Buffer: buf, ReadOnly: readOnly, SoftWrap: true}
}

// openFirstCall opens the first saved call so the workbench starts populated.
// With no call anywhere, it shows the first project's page instead of a blank
// workbench, so a project's settings stay one click away.
func (a *app) openFirstCall() {
	for _, p := range a.projects {
		if len(p.Calls) > 0 {
			a.openCall(p.ID, "", "", p.Calls[0].ID)
			return
		}
		for _, s := range p.Services {
			for _, o := range s.Operations {
				if len(o.Calls) > 0 {
					a.openCall(p.ID, s.ID, o.ID, o.Calls[0].ID)
					return
				}
			}
		}
	}
	if len(a.projects) > 0 {
		a.openProjectPage(a.projects[0].ID)
	}
}

// restoreTabs reopens the tabs a previous run left open, dropping keys whose
// request no longer exists. It reports whether the saved state was applied:
// false falls back to openFirstCall, as a first run or a workspace whose saved
// tabs have all been deleted does.
func (a *app) restoreTabs() bool {
	if !a.pendingTabsSaved {
		return false
	}
	if len(a.pendingTabs) == 0 {
		// The user had closed every tab: keep the workbench empty.
		a.savedUI = a.currentUI()
		return true
	}
	seen := make(map[string]bool, len(a.pendingTabs))
	kept := make([]string, 0, len(a.pendingTabs))
	for _, k := range a.pendingTabs {
		if seen[k] || a.findCallByKey(k) == nil {
			continue
		}
		seen[k] = true
		kept = append(kept, k)
	}
	if len(kept) == 0 {
		return false
	}
	// A state saved before the limit was lowered (or written by an older
	// version) may hold more tabs than allowed: drop the oldest, which are the
	// first in open order.
	if limit := a.tabLimit(); len(kept) > limit {
		drop := len(kept) - limit
		kept = kept[drop:]
		a.pendingActive -= drop
	}
	a.tabs = kept
	a.active = a.pendingActive
	if a.active < 0 || a.active >= len(a.tabs) {
		a.active = 0
	}
	pid, sid, oid, cid := splitKey(a.tabs[a.active])
	a.pid, a.sid, a.oid, a.cid = pid, sid, oid, cid
	a.selGroup = ""
	a.loadTab(a.tabs[a.active])
	// The restored state is what disk holds, so later tab changes compare
	// against it and get persisted.
	a.savedUI = a.currentUI()
	return true
}

// tabLimit returns the configured tab-count limit, falling back to the default
// when the stored value is unset or out of range.
func (a *app) tabLimit() int {
	if a.maxTabs >= minTabLimit && a.maxTabs <= maxTabLimit {
		return a.maxTabs
	}
	return defaultTabLimit
}

// applyMaxTabsText applies the manually entered tab limit when it is a valid
// number; anything else leaves the current limit in place.
func (a *app) applyMaxTabsText() {
	if v, err := strconv.Atoi(strings.TrimSpace(a.maxTabsText)); err == nil && v >= minTabLimit && v <= maxTabLimit {
		a.maxTabs = v
		// Enforce here, on the change, rather than inside the settings render:
		// closing tabs is a mutation and must not run every frame.
		a.enforceTabLimit("")
	}
}

// enforceTabLimit closes the earliest opened tabs with no unsaved edits until
// the strip is within its limit, never closing keep (the tab just opened). When
// every other tab has unsaved edits the limit is exceeded rather than losing
// changes, so the caller keeps the user's work.
func (a *app) enforceTabLimit(keep string) {
	closed := 0
	for len(a.tabs) > a.tabLimit() {
		victim := -1
		for i, k := range a.tabs {
			if k == keep || a.dirtyKey(k) {
				continue
			}
			victim = i
			break
		}
		if victim < 0 {
			break
		}
		a.removeTabAt(victim)
		closed++
	}
	if closed > 0 {
		// Say what happened: a tab vanishing on its own otherwise looks like
		// the app lost it.
		a.setStatus(fmt.Sprintf("标签页超过上限，已自动关闭 %d 个最早打开的标签", closed))
	}
}

// openCall opens a call in a tab, or switches to its tab if it is already open.
// Each tab keeps its own draft, so switching never discards unsaved edits.
func (a *app) openCall(pid, sid, oid, cid string) {
	if a.renamingID != "" {
		a.cancelInlineRename()
	}
	a.projectPage = false
	key := callKey(pid, sid, oid, cid)
	if prev := a.activeTabKey(); prev != "" {
		if prev == key {
			// Already the active tab: keep the editor's unsaved edits.
			a.pid, a.sid, a.oid, a.cid = pid, sid, oid, cid
			return
		}
		// Remember the tab we are leaving, edits included.
		a.drafts[prev] = a.captureDraft()
	}
	if !a.hasTabKey(key) {
		a.tabs = append(a.tabs, key)
		// A new tab goes at the end; scroll there so it is visible at once
		// instead of opening off the right edge of the strip.
		a.tabScroll.X = 1e9
		a.enforceTabLimit(key)
	}
	for i, k := range a.tabs {
		if k == key {
			a.active = i
		}
	}
	a.loadTab(key)
}

// activeTabKey is the key of the tab shown in the editor, "" when none.
func (a *app) activeTabKey() string {
	if a.active >= 0 && a.active < len(a.tabs) {
		return a.tabs[a.active]
	}
	return ""
}

// switchTab moves the selection delta tabs along the strip, wrapping around.
func (a *app) switchTab(delta int) {
	n := len(a.tabs)
	if n == 0 {
		return
	}
	i := a.active
	if i < 0 {
		i = 0
	} else {
		i = (i + delta) % n
		if i < 0 {
			i += n
		}
	}
	pid, sid, oid, cid := splitKey(a.tabs[i])
	a.openCall(pid, sid, oid, cid)
}

// closeActiveTab closes the tab in the editor, as its close button does.
func (a *app) closeActiveTab() {
	if key := a.activeTabKey(); key != "" {
		a.closeTabByKey(key)
	}
}

// captureDraft snapshots the live request form for the active tab.
func (a *app) captureDraft() *callDraft {
	return &callDraft{
		formValues: formValues{
			endpoint: a.endpoint, action: a.action, timeout: a.timeout,
			method: a.method, contentType: a.contentType, reqKind: a.reqKind,
			bodyType: a.bodyType, bodyFile: a.bodyFile,
			queryRows:  append([]queryRow(nil), a.queryRows...),
			bodyFields: append([]bodyField(nil), a.bodyFields...),
			headers:    append([]headerRow(nil), a.headers...),
			auth:       a.auth,
		},
		savedValues: savedValues{
			savedSnapshot: a.savedSnapshot, savedAction: a.savedAction,
			savedTimeout: a.savedTimeout, savedEndpoint: a.savedEndpoint,
			savedMethod: a.savedMethod, savedContentType: a.savedContentType,
			savedBodyType: a.savedBodyType, savedBodyFile: a.savedBodyFile,
			savedBodyFields: append([]bodyField(nil), a.savedBodyFields...),
			savedHeaders:    append([]headerRow(nil), a.savedHeaders...),
			savedAuth:       a.savedAuth,
		},
		body: a.xmlEd.Buffer.String(),
	}
}

// applyDraft puts a tab's saved form back into the editor.
func (a *app) applyDraft(d *callDraft) {
	a.formValues = d.formValues
	// The draft's slices are shared with it, so copy the ones the editor edits
	// in place; the rest are values.
	a.formValues.queryRows = append([]queryRow(nil), d.queryRows...)
	a.formValues.bodyFields = append([]bodyField(nil), d.bodyFields...)
	a.formValues.headers = append([]headerRow(nil), d.headers...)
	a.savedValues = d.savedValues
	a.savedValues.savedBodyFields = append([]bodyField(nil), d.savedBodyFields...)
	a.savedValues.savedHeaders = append([]headerRow(nil), d.savedHeaders...)
	a.querySrc = d.endpoint
	a.xmlEd.Buffer.Reset(d.body)
	a.xmlEd.Buffer.SetLanguage(a.editorLanguage(d.body))
}

// editorLanguage picks the code editor's syntax highlighting for a body based
// on the request's kind and content type: JSON, XML, or plain text.
func (a *app) editorLanguage(body string) *editor.Language {
	if a.isJSONRequest() {
		return editor.LanguageForText("request.json", body)
	}
	if a.isXMLRequest() {
		return editor.LanguageForText("request.xml", body)
	}
	return editor.LanguageForText("request.txt", body)
}

// syncRequestLanguage re-resolves the request editor's highlighting when the
// kind, body type or content type changed. force applies it unconditionally,
// for callers that just changed the body type themselves.
func (a *app) syncRequestLanguage(force bool) {
	key := a.reqKind + "\x00" + a.bodyType + "\x00" + a.contentType
	if !force && key == a.reqLangKey {
		return
	}
	a.reqLangKey = key
	a.xmlEd.Buffer.SetLanguage(a.editorLanguage(a.xmlEd.Buffer.String()))
}

// isJSONRequest reports whether the current request body is JSON, by body type
// first, then by content type, then by how the body is written.
func (a *app) isJSONRequest() bool {
	if a.reqKind == model.KindSOAP {
		return false
	}
	switch a.bodyType {
	case model.BodyJSON:
		return true
	case model.BodyXML, model.BodyText, model.BodyURLEncoded, model.BodyMultipart, model.BodyBinary, model.BodyNone:
		return false
	}
	ct := strings.ToLower(a.contentType)
	if strings.Contains(ct, "json") {
		return true
	}
	if strings.TrimSpace(a.contentType) != "" {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(a.xmlEd.Buffer.String()), "{") ||
		strings.HasPrefix(strings.TrimSpace(a.xmlEd.Buffer.String()), "[")
}

// isXMLRequest reports whether the request body is XML/SOAP.
func (a *app) isXMLRequest() bool {
	if a.reqKind == model.KindSOAP {
		return true
	}
	switch a.bodyType {
	case model.BodyXML:
		return true
	case model.BodyJSON, model.BodyText, model.BodyURLEncoded, model.BodyMultipart, model.BodyBinary, model.BodyNone:
		return false
	}
	ct := strings.ToLower(a.contentType)
	return strings.Contains(ct, "xml")
}

// loadTab makes key the active tab and shows its draft, or loads it from the
// store the first time. It does not capture the outgoing tab; callers do that
// first when they must keep it.
func (a *app) loadTab(key string) {
	pid, sid, oid, cid := splitKey(key)
	a.pid, a.sid, a.oid, a.cid = pid, sid, oid, cid
	// A revealed secret belongs to the request it was revealed on; switching
	// samples must not show the next request's credentials in clear text.
	a.showAuthSecret = false
	_, _, _, c := a.locate()
	if c == nil {
		return
	}
	// The tab strip should bring this tab into view, even when it is an old
	// tab outside the strip's current scroll window.
	a.revealTab = true
	a.reqDescription = c.Description
	if p := a.findProject(pid); p != nil {
		a.projHeaders = append([]model.Header(nil), p.Headers...)
	}
	if d, ok := a.drafts[key]; ok {
		a.applyDraft(d)
	} else {
		defKind := model.KindHTTP
		if sid != "" {
			defKind = model.KindSOAP
		}
		a.loadCallIntoForm(c, defKind)
		a.drafts[key] = a.captureDraft()
	}
	a.loadResponse(c)
	a.syncResponse()
}

// loadCallIntoForm fills the editable request fields from a stored call.
func (a *app) loadCallIntoForm(c *model.Call, defaultKind string) {
	kind := c.KindOrDefault(defaultKind)
	a.reqKind = kind
	a.reqDescription = c.Description
	a.endpoint = c.Endpoint
	a.action = c.Action
	a.method = model.EffectiveMethod(kind, c.Method)
	a.bodyFile = c.BodyFile
	a.bodyFields = bodyFieldsOf(c.BodyFields)
	bt := model.NormalizeBodyType(c.BodyType)
	if bt == "" {
		if kind == model.KindSOAP {
			bt = model.BodyXML
		} else {
			bt = model.InferBodyType(c.ContentType, c.Request)
		}
	}
	if kind == model.KindSOAP {
		bt = model.BodyXML
	}
	a.bodyType = bt
	a.contentType = c.ContentType
	if kind == model.KindSOAP {
		if strings.TrimSpace(a.contentType) == "" {
			a.contentType = model.DefaultContentType(kind)
		}
	} else if bt != model.BodyNone && strings.TrimSpace(a.contentType) == "" {
		a.contentType = model.BodyTypeContentType(bt)
	}
	a.timeout = formatTimeout(c.TimeoutMS)
	a.headers = make([]headerRow, 0, len(c.Headers))
	for _, h := range c.Headers {
		a.headers = append(a.headers, headerRow{Name: h.Name, Value: h.Value})
	}
	body := c.Request
	a.xmlEd.Buffer.Reset(body)
	a.xmlEd.Buffer.SetLanguage(a.editorLanguage(body))
	a.auth = authFormOf(c.Auth)
	a.queryRows = queryparams.Parse(a.endpoint)
	a.querySrc = a.endpoint
	a.savedSnapshot = body
	a.savedHeaders = append([]headerRow(nil), a.headers...)
	a.savedTimeout = a.timeout
	a.savedAction = a.action
	a.savedEndpoint = a.endpoint
	a.savedMethod = a.method
	a.savedContentType = a.contentType
	a.savedBodyType = a.bodyType
	a.savedBodyFields = append([]bodyField(nil), a.bodyFields...)
	a.savedBodyFile = a.bodyFile
	a.savedAuth = a.auth
}

// bodyFieldsOf converts the persisted body fields into editable rows.
func bodyFieldsOf(in []model.BodyField) []bodyField {
	if in == nil {
		return nil
	}
	out := make([]bodyField, len(in))
	for i, f := range in {
		out[i] = bodyField{Name: f.Name, Value: f.Value, Type: f.Type}
	}
	return out
}

// modelBodyFields converts editable rows back to the persisted form, dropping
// completely empty rows.
func modelBodyFields(rows []bodyField) []model.BodyField {
	var out []model.BodyField
	for _, r := range rows {
		if strings.TrimSpace(r.Name) == "" && strings.TrimSpace(r.Value) == "" {
			continue
		}
		typ := ""
		if r.Type == "file" {
			typ = "file"
		}
		out = append(out, model.BodyField{Name: r.Name, Value: r.Value, Type: typ})
	}
	return out
}

// openBulkEdit shows the current fields as editable text, one "name: value" per
// line, so a list copied from elsewhere can replace them all at once.
func (a *app) openBulkEdit() {
	lines := make([]string, 0, len(a.bodyFields))
	for _, f := range a.bodyFields {
		if strings.TrimSpace(f.Name) == "" && strings.TrimSpace(f.Value) == "" {
			continue
		}
		lines = append(lines, f.Name+": "+f.Value)
	}
	a.bulkText = strings.Join(lines, "\n")
	a.bulkOpen = true
}

// applyBulkEdit replaces the field rows from the bulk text. A line reads
// "name: value" or "name=value"; a line without either is a bare field name.
func (a *app) applyBulkEdit() {
	// Keep a file part's type when its name survives the bulk edit, so pasting
	// the same text back does not silently turn uploads into text fields.
	types := make(map[string]string, len(a.bodyFields))
	for _, f := range a.bodyFields {
		if f.Type != "" {
			types[f.Name] = f.Type
		}
	}
	var out []bodyField
	for _, line := range strings.Split(a.bulkText, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		name, value := line, ""
		if i := strings.IndexAny(line, ":="); i >= 0 {
			name = strings.TrimSpace(line[:i])
			value = strings.TrimSpace(line[i+1:])
		}
		if name == "" {
			continue
		}
		out = append(out, bodyField{Name: name, Value: value, Type: types[name]})
	}
	a.bodyFields = out
	a.bulkOpen = false
}

// fieldIsFile reports whether a field row uploads a file rather than text.
func fieldIsFile(typ string) bool { return typ == "file" }

// setBodyType switches the plain-HTTP body shape and aligns the content type
// with it, seeding one empty field row for the form-based types.
func (a *app) setBodyType(bt string) {
	bt = model.NormalizeBodyType(bt)
	if bt == "" {
		return
	}
	a.bodyType = bt
	if bt == model.BodyNone {
		a.contentType = ""
	} else if ct := model.BodyTypeContentType(bt); ct != "" {
		a.contentType = ct
	}
	if model.BodyTypeHasFields(bt) && len(a.bodyFields) == 0 {
		a.bodyFields = append(a.bodyFields, bodyField{})
	}
	a.syncRequestLanguage(true)
}

// loadResponse shows the call's last saved response, if any.
func (a *app) loadResponse(c *model.Call) {
	if c.Response != nil {
		a.hasResp = true
		a.resp = model.SendResponse{
			Status:     c.Response.Status,
			StatusText: c.Response.StatusText,
			Headers:    c.Response.Headers,
			Body:       c.Response.Body,
			DurationMS: c.Response.DurationMS,
			Size:       c.Response.Size,
			Truncated:  c.Response.Truncated,
		}
	} else {
		a.hasResp = false
		a.resp = model.SendResponse{}
	}
}

// closeTab closes tab i, asking first when it holds unsaved edits.
func (a *app) closeTab(i int) {
	if i < 0 || i >= len(a.tabs) {
		return
	}
	key := a.tabs[i]
	if a.dirtyKey(key) {
		a.askConfirm("该请求有未保存的修改，关闭标签会丢失。确定关闭？", "关闭标签", func() {
			for j, k := range a.tabs {
				if k == key {
					a.removeTabAt(j)
					return
				}
			}
		})
		return
	}
	a.removeTabAt(i)
}

// removeTabAt removes tab i and keeps the active tab in step, discarding only
// that tab's draft.
func (a *app) removeTabAt(i int) {
	if i < 0 || i >= len(a.tabs) {
		return
	}
	key := a.tabs[i]
	closingActive := i == a.active
	a.tabs = append(a.tabs[:i], a.tabs[i+1:]...)
	delete(a.drafts, key)
	delete(a.sentPreviews, key)
	a.clearBinaryCache()
	if len(a.tabs) == 0 {
		a.clearSelection()
		return
	}
	if i < a.active {
		a.active--
	}
	if closingActive {
		if a.active >= len(a.tabs) {
			a.active = len(a.tabs) - 1
		}
		a.loadTab(a.tabs[a.active])
	}
}

// closeTabsUnder closes every tab whose key matches, keeping the others and
// their drafts, and moving the selection back to a surviving tab.
func (a *app) closeTabsUnder(match func(key string) bool) {
	activeKey := a.activeTabKey()
	if activeKey != "" {
		a.drafts[activeKey] = a.captureDraft()
	}
	kept := make([]string, 0, len(a.tabs))
	closed := false
	for _, k := range a.tabs {
		if match(k) {
			delete(a.drafts, k)
			delete(a.sentPreviews, k)
			closed = true
			continue
		}
		kept = append(kept, k)
	}
	if !closed {
		return
	}
	a.clearBinaryCache()
	a.tabs = kept
	if len(a.tabs) == 0 {
		a.clearSelection()
		return
	}
	if activeKey != "" && a.hasTabKey(activeKey) {
		a.pid, a.sid, a.oid, a.cid = splitKey(activeKey)
		for i, k := range a.tabs {
			if k == activeKey {
				a.active = i
			}
		}
		return
	}
	if a.active >= len(a.tabs) {
		a.active = len(a.tabs) - 1
	}
	if a.active < 0 {
		a.active = 0
	}
	a.loadTab(a.tabs[a.active])
}

// closeTabByKey closes the tab with this key, asking first when it is dirty.
func (a *app) closeTabByKey(key string) {
	for i, k := range a.tabs {
		if k == key {
			a.closeTab(i)
			return
		}
	}
}

// closeTabsConfirm closes the tabs selected by match, asking once when any of
// them holds unsaved edits so a bulk close cannot silently drop changes.
func (a *app) closeTabsConfirm(match func(key string) bool, label string) {
	keys := map[string]bool{}
	dirty := 0
	for _, k := range a.tabs {
		if !match(k) || keys[k] {
			continue
		}
		keys[k] = true
		if a.dirtyKey(k) {
			dirty++
		}
	}
	if len(keys) == 0 {
		return
	}
	closeThem := func() {
		a.closeTabsUnder(func(k string) bool { return keys[k] })
	}
	if dirty > 0 {
		a.askConfirm(fmt.Sprintf("选中的标签中有 %d 个未保存的修改，关闭会丢失。确定关闭？", dirty), label, closeThem)
		return
	}
	closeThem()
}

// closeOtherTabs closes every tab except key.
func (a *app) closeOtherTabs(key string) {
	a.closeTabsConfirm(func(k string) bool { return k != key }, "关闭其他标签")
}

// closeTabsOnSide closes the tabs left (side < 0) or right (side > 0) of key.
func (a *app) closeTabsOnSide(key string, side int) {
	at := -1
	for i, k := range a.tabs {
		if k == key {
			at = i
			break
		}
	}
	if at < 0 {
		return
	}
	if side < 0 {
		a.closeTabsConfirm(func(k string) bool {
			for i := 0; i < at; i++ {
				if a.tabs[i] == k {
					return true
				}
			}
			return false
		}, "关闭左侧标签")
		return
	}
	a.closeTabsConfirm(func(k string) bool {
		for i := at + 1; i < len(a.tabs); i++ {
			if a.tabs[i] == k {
				return true
			}
		}
		return false
	}, "关闭右侧标签")
}

func callKey(pid, sid, oid, cid string) string {
	return pid + "/" + sid + "/" + oid + "/" + cid
}

func splitKey(key string) (pid, sid, oid, cid string) {
	parts := strings.Split(key, "/")
	if len(parts) != 4 {
		return "", "", "", ""
	}
	return parts[0], parts[1], parts[2], parts[3]
}

func (a *app) hasTabKey(key string) bool {
	for _, k := range a.tabs {
		if k == key {
			return true
		}
	}
	return false
}

// callTitle returns the name shown for a call key.
func (a *app) callTitle(key string) string {
	pid, sid, oid, cid := splitKey(key)
	p := a.findProject(pid)
	if p == nil {
		return "请求"
	}
	if sid != "" {
		for _, s := range p.Services {
			if s.ID != sid {
				continue
			}
			for _, o := range s.Operations {
				if o.ID != oid {
					continue
				}
				for _, c := range o.Calls {
					if c.ID == cid {
						return c.Title
					}
				}
				return o.Name
			}
		}
		return "请求"
	}
	for _, c := range p.Calls {
		if c.ID == cid {
			return c.Title
		}
	}
	return "请求"
}

// callMethod returns the HTTP method shown on a tab's badge.
func (a *app) callMethod(key string) string {
	c := a.findCallByKey(key)
	if c == nil {
		return "POST"
	}
	_, sid, _, _ := splitKey(key)
	defKind := model.KindHTTP
	if sid != "" {
		defKind = model.KindSOAP
	}
	return model.EffectiveMethod(c.KindOrDefault(defKind), c.Method)
}
