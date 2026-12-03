package main

import (
	"strings"

	"soapgo/internal/model"
)

// expandedAt reports whether a tree node shows its children.
func (a *app) expandedAt(id string, fallback bool) bool {
	v, ok := a.expanded[id]
	if !ok {
		return fallback
	}
	return v
}

func (a *app) toggleExpanded(id string, fallback bool) {
	a.expanded[id] = !a.expandedAt(id, fallback)
}

// findProject returns the project with the given id.
func (a *app) findProject(id string) *model.Project {
	for i := range a.projects {
		if a.projects[i].ID == id {
			return &a.projects[i]
		}
	}
	return nil
}

// locate returns pointers to the selected project, service, operation and call.
// For a native request (one stored under Project.Calls, not under an operation)
// s and o are nil and c is looked up among the project's own calls.
func (a *app) locate() (p *model.Project, s *model.Service, o *model.Operation, c *model.Call) {
	p = a.findProject(a.pid)
	if p == nil {
		return
	}
	if a.sid != "" {
		for i := range p.Services {
			if p.Services[i].ID == a.sid {
				s = &p.Services[i]
				break
			}
		}
		if s == nil {
			return
		}
		for i := range s.Operations {
			if s.Operations[i].ID == a.oid {
				o = &s.Operations[i]
				break
			}
		}
		if o == nil {
			return
		}
		for i := range o.Calls {
			if o.Calls[i].ID == a.cid {
				c = &o.Calls[i]
				break
			}
		}
		return
	}
	for i := range p.Calls {
		if p.Calls[i].ID == a.cid {
			c = &p.Calls[i]
			break
		}
	}
	return
}

// targetCall returns the call the editor's save/send actions must act on. The
// editor always shows the active tab, so when a tab is open the target is that
// tab's call even if the tree selection sits on a different request (for
// example after a cancelled delete). Without a tab it falls back to the tree
// selection. It keeps a.pid/sid/oid/cid in step so the tree highlight matches
// what is saved.
func (a *app) targetCall() (p *model.Project, s *model.Service, o *model.Operation, c *model.Call) {
	if key := a.activeTabKey(); key != "" {
		a.pid, a.sid, a.oid, a.cid = splitKey(key)
	}
	return a.locate()
}

// findCallByKey resolves an open tab's call, whether it is an operation sample
// or a native project/group request.
func (a *app) findCallByKey(key string) *model.Call {
	pid, sid, oid, cid := splitKey(key)
	p := a.findProject(pid)
	if p == nil {
		return nil
	}
	if sid != "" {
		for si := range p.Services {
			if p.Services[si].ID != sid {
				continue
			}
			for oi := range p.Services[si].Operations {
				if p.Services[si].Operations[oi].ID != oid {
					continue
				}
				for ci := range p.Services[si].Operations[oi].Calls {
					if p.Services[si].Operations[oi].Calls[ci].ID == cid {
						return &p.Services[si].Operations[oi].Calls[ci]
					}
				}
			}
		}
		return nil
	}
	for i := range p.Calls {
		if p.Calls[i].ID == cid {
			return &p.Calls[i]
		}
	}
	return nil
}

// selectedProject returns the project of the selection, if any.
func (a *app) selectedProject() *model.Project {
	return a.findProject(a.pid)
}

// selectedProjectHost returns the selected project's host, "" when none.
func (a *app) selectedProjectHost() string {
	if p := a.selectedProject(); p != nil {
		return p.Host
	}
	return ""
}

// projectCounts reports the size of a project for its page: folders, requests
// (native calls plus operation samples), services and operations.
func projectCounts(p *model.Project) (groups, calls, services, ops int) {
	if p == nil {
		return
	}
	groups = len(p.Groups)
	calls = len(p.Calls)
	for _, s := range p.Services {
		services++
		for _, o := range s.Operations {
			ops++
			calls += len(o.Calls)
		}
	}
	return
}

// startInlineRename turns the tree node id into an input holding name, focused
// with its text selected, instead of opening a dialog.
func (a *app) startInlineRename(id, name string) {
	if id == "" {
		return
	}
	a.renamingID = id
	a.renameInput = name
	a.renameFocused = false
	a.renameRef.SelectAll()
}

// cancelInlineRename drops an inline rename without changing the tree.
func (a *app) cancelInlineRename() {
	a.renamingID = ""
	a.renameInput = ""
	a.renameFocused = false
}

// commitInlineRename writes the draft name back to the node being edited.
func (a *app) commitInlineRename(it treeItem) {
	id := renameTargetID(it)
	if id == "" || a.renamingID != id {
		return
	}
	name := strings.TrimSpace(a.renameInput)
	a.renamingID = ""
	a.renameInput = ""
	a.renameFocused = false
	if name == "" {
		return
	}
	switch it.kind {
	case "project":
		a.selGroup = ""
		a.pid, a.sid, a.oid, a.cid = it.pid, "", "", ""
		a.renameProject(name)
	case "group":
		a.renameGroupAt(it.pid, it.gid, name)
	case "call":
		// Rename by id, without moving the selection: the editor may still hold
		// another call, and leaving cid on this one would let Ctrl+S overwrite it.
		a.renameCallAt(it.pid, it.sid, it.oid, it.cid, name)
	}
}

// renameTargetID returns the id an inline rename edits, or "" when the row is
// not renameable.
func renameTargetID(it treeItem) string {
	switch it.kind {
	case "project":
		return it.pid
	case "group":
		return it.gid
	case "call":
		return it.cid
	}
	return ""
}

// saveCall writes the form back to the selected call.
func (a *app) saveCall() {
	p, s, o, c := a.targetCall()
	if p == nil || c == nil {
		a.errMsg = "请先选择一个请求"
		return
	}
	call := *c
	call.Endpoint = strings.TrimSpace(a.endpoint)
	call.Action = strings.TrimSpace(a.action)
	call.Kind = a.reqKind
	call.Method = model.EffectiveMethod(a.reqKind, a.method)
	call.ContentType = strings.TrimSpace(a.contentType)
	if a.reqKind == model.KindHTTP {
		call.BodyType = a.bodyType
		call.BodyFields = modelBodyFields(a.bodyFields)
		call.BodyFile = a.bodyFile
	} else {
		call.BodyType = ""
		call.BodyFields = nil
		call.BodyFile = ""
	}
	call.Request = a.xmlEd.Buffer.String()
	call.TimeoutMS = parseTimeout(a.timeout)
	call.Headers = headersFromRows(a.headers)
	call.Auth = a.auth.modelAuth()
	var err error
	if s != nil && o != nil {
		err = a.st.UpdateCall(p.ID, s.ID, o.ID, call)
	} else {
		err = a.st.UpdateProjectCall(p.ID, call)
	}
	if err != nil {
		a.errMsg = "无法保存：" + err.Error()
		return
	}
	a.savedSnapshot = call.Request
	a.savedHeaders = append([]headerRow(nil), a.headers...)
	a.savedAuth = a.auth
	a.savedTimeout = a.timeout
	a.savedAction = call.Action
	a.savedEndpoint = call.Endpoint
	a.savedMethod = call.Method
	a.savedContentType = call.ContentType
	a.savedBodyType = a.bodyType
	a.savedBodyFields = append([]bodyField(nil), a.bodyFields...)
	a.savedBodyFile = a.bodyFile
	// Keep the editor's kind/method in step with what was persisted.
	a.method = call.Method
	if key := a.activeTabKey(); key != "" {
		a.drafts[key] = a.captureDraft()
	}
	a.errMsg = ""
	a.setStatus("已保存：" + call.Title)
	a.reload()
}

// deleteCall removes the selected sample, after confirmation.
func (a *app) deleteCall() {
	p, s, o, c := a.locate()
	if p == nil || c == nil {
		a.errMsg = "请先选择一个请求"
		return
	}
	sid, oid := "", ""
	if s != nil && o != nil {
		sid, oid = s.ID, o.ID
	}
	a.deleteCallAt(p.ID, sid, oid, c.ID)
}

// deleteCallAt removes one sample by id, after confirmation. It does not move
// the tree selection first, so cancelling the dialog cannot leave the selection
// on a request whose body the editor does not hold (which would let a later
// Ctrl+S overwrite it).
func (a *app) deleteCallAt(pid, sid, oid, cid string) {
	if pid == "" || cid == "" {
		a.errMsg = "请先选择一个请求"
		return
	}
	a.askConfirm("确定删除该请求？", "删除", func() {
		var err error
		if sid != "" {
			err = a.st.DeleteCall(pid, sid, oid, cid)
		} else {
			err = a.st.DeleteProjectCall(pid, cid)
		}
		if err != nil {
			a.errMsg = "无法删除：" + err.Error()
			return
		}
		a.setStatus("已删除请求")
		a.reload()
		a.aFromCallRemoved(pid, sid, oid, cid)
	})
}

// aFromCallRemoved closes the deleted call's tab, or keeps the tab actually
// shown when the deleted call was not open, and leaves other tabs alone.
func (a *app) aFromCallRemoved(pid, sid, oid, cid string) {
	key := callKey(pid, sid, oid, cid)
	if a.hasTabKey(key) {
		for i, k := range a.tabs {
			if k == key {
				a.removeTabAt(i)
				break
			}
		}
		if at := a.activeTabKey(); at != "" {
			a.pid, a.sid, a.oid, a.cid = splitKey(at)
		}
		return
	}
	// Not open: the tree selection was moved to it only to target the delete, so
	// keep showing the active tab (and its unsaved edits) instead of blanking it.
	if at := a.activeTabKey(); at != "" {
		a.drafts[at] = a.captureDraft()
		a.loadTab(at)
		return
	}
	if a.pid == pid && a.sid == sid && a.oid == oid && a.cid == cid {
		a.clearEditor()
	}
}

// newCall adds a fresh sample under the selected operation.
func (a *app) newCall() {
	p, s, o, _ := a.locate()
	if p == nil || s == nil || o == nil {
		a.errMsg = "请先选择一个操作"
		return
	}
	call, err := a.st.AddCall(p.ID, s.ID, o.ID, model.Call{
		Title:    "新请求",
		Endpoint: o.Endpoint,
		Action:   o.SoapAction,
		Request:  o.DefaultRequestBody(),
	})
	if err != nil {
		a.errMsg = "无法新建请求：" + err.Error()
		return
	}
	a.reload()
	a.openCall(p.ID, s.ID, o.ID, call.ID)
	a.setStatus("已新建请求样例")
}

// newProjectCall adds a plain HTTP request under the selected project or one of
// its groups (folderID "" is the project root).
func (a *app) newProjectCall(folderID string) {
	p := a.selectedProject()
	if p == nil {
		a.errMsg = "请先选择一个项目"
		return
	}
	call, err := a.st.AddProjectCall(p.ID, folderID, model.Call{
		Title:    "新请求",
		Method:   "GET",
		BodyType: model.BodyNone,
	})
	if err != nil {
		a.errMsg = "无法新建请求：" + err.Error()
		return
	}
	a.reload()
	a.openCall(p.ID, "", "", call.ID)
	a.setStatus("已新建请求")
}

// moveProjectCall moves a native request into folderID ("" for the project
// root) when it is dragged onto a folder or the project row.
func (a *app) moveProjectCall(pid, cid, folderID string) {
	if err := a.st.MoveProjectCall(pid, cid, folderID); err != nil {
		a.errMsg = "无法移动请求：" + err.Error()
		return
	}
	if folderID != "" {
		a.expanded[folderID] = true
	}
	a.setStatus("已移动请求")
	a.reload()
}

// newGroup creates a folder under the selected project or group.
func (a *app) newGroup(parentID, name string) {
	p := a.selectedProject()
	if p == nil {
		a.errMsg = "请先选择一个项目"
		return
	}
	if _, err := a.st.AddGroup(p.ID, name, parentID); err != nil {
		a.errMsg = "无法新建目录：" + err.Error()
		return
	}
	if parentID != "" {
		a.expanded[parentID] = true
	}
	a.setStatus("已新建目录")
	a.reload()
}

// renameGroupAt renames a folder by id without moving the selection.
func (a *app) renameGroupAt(pid, gid, name string) {
	if err := a.st.RenameGroup(pid, gid, name); err != nil {
		a.errMsg = "无法重命名目录：" + err.Error()
		return
	}
	a.setStatus("已重命名目录")
	a.reload()
}

// deleteGroup removes a folder and everything inside it, after confirmation,
// then closes the tabs of the removed requests.
func (a *app) deleteGroup(pid, gid, name string) {
	a.askConfirm("确定删除目录「"+name+"」及其下所有请求？", "删除", func() {
		removed, err := a.st.DeleteGroup(pid, gid)
		if err != nil {
			a.errMsg = "无法删除目录：" + err.Error()
			return
		}
		a.setStatus("已删除目录")
		a.reload()
		doomed := map[string]bool{}
		for _, id := range removed {
			doomed[id] = true
		}
		a.closeTabsUnder(func(k string) bool {
			kp, _, _, kc := splitKey(k)
			return kp == pid && doomed[kc]
		})
	})
}

// duplicateCall copies the selected sample.
func (a *app) duplicateCall() {
	p, s, o, c := a.locate()
	if p == nil || c == nil {
		a.errMsg = "请先选择一个请求"
		return
	}
	var copied model.Call
	var err error
	if s != nil && o != nil {
		copied, err = a.st.DuplicateCall(p.ID, s.ID, o.ID, c.ID)
		if err == nil {
			a.reload()
			a.openCall(p.ID, s.ID, o.ID, copied.ID)
		}
	} else {
		copied, err = a.st.DuplicateProjectCall(p.ID, c.ID)
		if err == nil {
			a.reload()
			a.openCall(p.ID, "", "", copied.ID)
		}
	}
	if err != nil {
		a.errMsg = "无法复制：" + err.Error()
		return
	}
	a.setStatus("已复制请求")
}

// deleteOperation removes the selected operation and everything under it.
func (a *app) deleteOperation() {
	p, s, o, _ := a.locate()
	if p == nil || s == nil || o == nil {
		a.errMsg = "请先选择一个操作"
		return
	}
	pid, sid, oid := p.ID, s.ID, o.ID
	a.askConfirm("确定删除该操作及其下所有请求？", "删除", func() {
		if err := a.st.DeleteOperation(pid, sid, oid); err != nil {
			a.errMsg = "无法删除操作：" + err.Error()
			return
		}
		a.setStatus("已删除操作")
		a.reload()
		a.closeTabsUnder(func(k string) bool {
			kp, ks, ko, _ := splitKey(k)
			return kp == pid && ks == sid && ko == oid
		})
	})
}

// addService creates a service in the selected project.
func (a *app) addService(name string) {
	p := a.selectedProject()
	if p == nil {
		a.errMsg = "请先选择一个项目"
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "新服务"
	}
	if _, err := a.st.AddService(p.ID, model.Service{Name: name}); err != nil {
		a.errMsg = "无法新建服务：" + err.Error()
		return
	}
	a.setStatus("已新建服务：" + name)
	a.reload()
}

// addOperation creates an operation in the selected service.
func (a *app) addOperation(name string) {
	p, s, _, _ := a.locate()
	if p == nil || s == nil {
		a.errMsg = "请先选择一个服务"
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "新操作"
	}
	if _, err := a.st.AddOperation(p.ID, s.ID, model.Operation{Name: name}); err != nil {
		a.errMsg = "无法新建操作：" + err.Error()
		return
	}
	a.setStatus("已新建操作：" + name)
	a.reload()
}

// renameCall changes the selected sample's title.
func (a *app) renameCall(title string) {
	a.renameCallAt(a.pid, a.sid, a.oid, a.cid, title)
}

// renameCallAt renames one sample by id without touching the current selection,
// so a context-menu rename cannot leave the selection on a sample whose body
// the editor does not hold. sid/oid are empty for a native project request.
func (a *app) renameCallAt(pid, sid, oid, cid, title string) {
	title = strings.TrimSpace(title)
	if title == "" {
		a.errMsg = "请求名称不能为空"
		return
	}
	p := a.findProject(pid)
	if p == nil {
		a.errMsg = "请先选择一个请求"
		return
	}
	if sid != "" {
		for si := range p.Services {
			if p.Services[si].ID != sid {
				continue
			}
			for oi := range p.Services[si].Operations {
				if p.Services[si].Operations[oi].ID != oid {
					continue
				}
				op := &p.Services[si].Operations[oi]
				for ci := range op.Calls {
					if op.Calls[ci].ID != cid {
						continue
					}
					call := op.Calls[ci]
					call.Title = title
					if err := a.st.UpdateCall(pid, sid, oid, call); err != nil {
						a.errMsg = "无法重命名：" + err.Error()
						return
					}
					a.setStatus("已重命名请求")
					a.reload()
					return
				}
			}
		}
	} else {
		for ci := range p.Calls {
			if p.Calls[ci].ID != cid {
				continue
			}
			call := p.Calls[ci]
			call.Title = title
			if err := a.st.UpdateProjectCall(pid, call); err != nil {
				a.errMsg = "无法重命名：" + err.Error()
				return
			}
			a.setStatus("已重命名请求")
			a.reload()
			return
		}
	}
	a.errMsg = "找不到要重命名的请求"
}

// deleteService removes the selected service.
func (a *app) deleteService() {
	p, s, _, _ := a.locate()
	if p == nil || s == nil {
		a.errMsg = "请先选择一个服务"
		return
	}
	pid, sid := p.ID, s.ID
	a.askConfirm("确定删除该服务及其下所有操作？", "删除", func() {
		if err := a.st.DeleteService(pid, sid); err != nil {
			a.errMsg = "无法删除服务：" + err.Error()
			return
		}
		a.setStatus("已删除服务")
		a.reload()
		a.closeTabsUnder(func(k string) bool {
			kp, ks, _, _ := splitKey(k)
			return kp == pid && ks == sid
		})
	})
}

// clearEditor empties the request form and response view without touching the
// open tabs or their drafts.
func (a *app) clearEditor() {
	a.pid, a.sid, a.oid, a.cid = "", "", "", ""
	a.selGroup = ""
	a.endpoint, a.action = "", ""
	a.method = "POST"
	a.reqKind = model.KindHTTP
	a.reqDescription = ""
	a.bodyType = model.BodyNone
	a.bodyFields = nil
	a.bodyFile = ""
	a.contentType = ""
	a.queryRows = nil
	a.querySrc = ""
	a.headers = nil
	a.auth = authForm{Type: "none", Enabled: true}
	a.showAuthSecret = false
	a.projHeaders = nil
	a.xmlEd.Buffer.Reset("")
	a.respEd.Buffer.Reset("")
	a.hasResp = false
	a.resp = model.SendResponse{}
	a.savedSnapshot, a.savedTimeout, a.savedAction = "", "", ""
	a.savedEndpoint = ""
	a.savedMethod, a.savedContentType = "", ""
	a.savedBodyType, a.savedBodyFile = "", ""
	a.savedBodyFields = nil
	a.savedHeaders = nil
	a.savedAuth = authForm{Type: "none", Enabled: true}
}

// clearSelection resets the editor and closes every tab, for actions that
// replace the active workspace.
func (a *app) clearSelection() {
	a.projectPage = false
	a.hostInput = ""
	a.clearEditor()
	a.tabs = nil
	a.active = -1
	a.drafts = map[string]*callDraft{}
	a.sentPreviews = map[string]string{}
	a.clearBinaryCache()
}
