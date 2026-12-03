package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"soapgo/internal/fileutil"
	"soapgo/internal/httpfile"
	"soapgo/internal/model"
	"soapgo/internal/openapi"
	"soapgo/internal/soapuiproj"
	"soapgo/internal/store"
	"soapgo/internal/updatecheck"
	"soapgo/internal/wsdl"
	"soapgo/internal/wsdlfetch"
)

// exportProject writes the selected project as SoapUI-compatible XML. Native
// (plain HTTP) projects have no SoapUI representation and are refused.
func (a *app) exportProject(path string) {
	p := a.selectedProject()
	if p == nil {
		a.errMsg = "请先选择一个项目"
		return
	}
	if !p.CanExportSoapUI() {
		a.errMsg = "普通 HTTP 项目不支持导出 SoapUI XML"
		return
	}
	data, err := soapuiproj.Marshal(*p)
	if err != nil {
		a.errMsg = "无法生成 SoapUI XML：" + err.Error()
		return
	}
	if err := fileutil.WriteAtomic(path, data, 0o644); err != nil {
		a.errMsg = "无法写出文件：" + err.Error()
		return
	}
	a.setStatus("已导出 SoapUI XML：" + filepath.Base(path))
}

// ---- project & workspace management ----

func (a *app) createProject(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "新建项目"
	}
	saved, err := a.st.AddProject(model.Project{Name: name, Source: model.SourceNative})
	if err != nil {
		a.errMsg = "无法新建项目：" + err.Error()
		return
	}
	a.pid, a.sid, a.oid, a.cid = saved.ID, "", "", ""
	a.reload()
	a.openProjectPage(saved.ID)
	a.setStatus("已新建项目：" + saved.Name)
}

func (a *app) deleteProject() {
	p := a.selectedProject()
	if p == nil {
		a.errMsg = "请先选择一个项目"
		return
	}
	pid, name := p.ID, p.Name
	a.askConfirm("确定删除整个项目「"+name+"」？", "删除", func() {
		if err := a.st.DeleteProject(pid); err != nil {
			a.errMsg = "无法删除项目：" + err.Error()
			return
		}
		a.setStatus("已删除项目：" + name)
		a.reload()
		a.closeTabsUnder(func(k string) bool {
			kp, _, _, _ := splitKey(k)
			return kp == pid
		})
		if a.pid == pid {
			a.pid, a.sid, a.oid, a.cid = "", "", "", ""
			a.projectPage = false
		}
	})
}

func (a *app) renameProject(name string) {
	p := a.selectedProject()
	if p == nil {
		a.errMsg = "请先选择一个项目"
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		a.errMsg = "项目名称不能为空"
		return
	}
	if err := a.st.RenameProject(p.ID, name); err != nil {
		a.errMsg = "无法重命名：" + err.Error()
		return
	}
	a.setStatus("项目已重命名")
	a.reload()
}

// importSoapUI parses a SoapUI project file and adds it.
func (a *app) importSoapUI(path string) {
	data, err := readFileLimited(path, maxImportBytes)
	if err != nil {
		a.errMsg = "无法读取文件：" + err.Error()
		return
	}
	project, err := soapuiproj.Parse(data)
	if err != nil {
		a.errMsg = "无法解析 SoapUI 项目：" + err.Error()
		return
	}
	if project.Name == "" {
		project.Name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	if _, err := a.st.AddProject(*project); err != nil {
		a.errMsg = "无法保存项目：" + err.Error()
		return
	}
	a.reload()
	a.setStatus("已导入 SoapUI 项目：" + project.Name)
}

// importOpenAPI parses an OpenAPI 3.x document (JSON or YAML) and adds it as a
// native project: one folder per tag, one request per operation.
func (a *app) importOpenAPI(path string) {
	data, err := readFileLimited(path, maxImportBytes)
	if err != nil {
		a.errMsg = "无法读取文件：" + err.Error()
		return
	}
	project, err := openapi.Parse(data, path)
	if err != nil {
		a.errMsg = "无法解析 OpenAPI：" + err.Error()
		return
	}
	saved, err := a.st.AddProject(*project)
	if err != nil {
		a.errMsg = "无法保存项目：" + err.Error()
		return
	}
	a.reload()
	a.setStatus(fmt.Sprintf("已导入 OpenAPI：%s（%d 个接口）", saved.Name, len(saved.Calls)))
}

// importHTTPFile parses a JetBrains HTTP Client .http / .rest file and adds it as
// a native project: one request per "###" block, with comments and debug code
// dropped.
func (a *app) importHTTPFile(path string) {
	data, err := readFileLimited(path, maxImportBytes)
	if err != nil {
		a.errMsg = "无法读取文件：" + err.Error()
		return
	}
	project, err := httpfile.Parse(data, path)
	if err != nil {
		a.errMsg = "无法解析 .http 文件：" + err.Error()
		return
	}
	saved, err := a.st.AddProject(*project)
	if err != nil {
		a.errMsg = "无法保存项目：" + err.Error()
		return
	}
	a.reload()
	a.setStatus(fmt.Sprintf("已导入 .http：%s（%d 个请求）", saved.Name, len(saved.Calls)))
}

// exportOpenAPI writes the selected native project as an OpenAPI 3.x document
// in the requested format ("json" or "yaml").
func (a *app) exportOpenAPI(format string) {
	p := a.selectedProject()
	if p == nil {
		a.errMsg = "请先选择一个项目"
		return
	}
	if !p.CanExportOpenAPI() {
		a.errMsg = "只有普通 HTTP 项目可以导出 OpenAPI"
		return
	}
	doc, err := openapi.Build(*p)
	if err != nil {
		a.errMsg = "无法生成 OpenAPI：" + err.Error()
		return
	}
	data, err := openapi.Marshal(doc, format)
	if err != nil {
		a.errMsg = "无法生成 OpenAPI：" + err.Error()
		return
	}
	ext := "yaml"
	if strings.EqualFold(format, "json") {
		ext = "json"
	}
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent: a.win, Title: "导出 OpenAPI",
		DefaultPath: p.Name + ".openapi." + ext,
		Filters:     []mygo.FileFilter{{Name: "OpenAPI " + strings.ToUpper(ext), Extensions: []string{ext}}},
	})
	if err != nil || path == "" {
		return
	}
	if err := fileutil.WriteAtomic(path, data, 0o644); err != nil {
		a.errMsg = "无法写入文件：" + err.Error()
		return
	}
	a.setStatus("已导出 OpenAPI：" + filepath.Base(path))
}

// importWSDLFile parses a WSDL file and adds a project.
func (a *app) importWSDLFile(path string) {
	data, err := readFileLimited(path, maxImportBytes)
	if err != nil {
		a.errMsg = "无法读取文件：" + err.Error()
		return
	}
	res, err := wsdl.Parse(data)
	if err != nil {
		a.errMsg = "无法解析 WSDL：" + err.Error()
		return
	}
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	a.persistWSDL(a.st, res, name, path, model.SourceWSDL)
}

// importWSDLURL downloads and parses a WSDL in the background, so a slow server
// cannot freeze the window while the import dialog waits.
func (a *app) importWSDLURL(rawURL string) {
	url := strings.TrimSpace(rawURL)
	if url == "" {
		a.errMsg = "请填写 WSDL URL"
		return
	}
	if a.importing {
		return
	}
	// Resolve the proxy on the UI thread; the fetch only reads this copy.
	proxy := a.importProxy()
	a.importing = true
	a.importErr = ""
	a.errMsg = ""
	// The import belongs to the workspace it started in: switching while the
	// download runs must not move the new project to the newly active store.
	st := a.st
	go func() {
		fetched, err := wsdlfetch.Fetch(url, proxy)
		var res *wsdl.Result
		if err == nil {
			res, err = wsdl.Parse(fetched.Data)
			if err != nil {
				err = fmt.Errorf("无法解析 WSDL：%w", err)
			}
		} else {
			err = fmt.Errorf("无法获取 WSDL：%w", err)
		}
		mygo.RunOnMain(func() {
			a.importing = false
			if err != nil {
				a.errMsg = err.Error()
				a.importErr = err.Error()
			} else {
				a.persistWSDL(st, res, fetched.Name, fetched.FinalURL, model.SourceWSDLURL)
				a.importErr = ""
				a.importOpen = false
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// importProxy resolves the proxy choice of the import dialog.
func (a *app) importProxy() *model.ProxySettings {
	switch a.importProxySel {
	case "系统代理":
		return &model.ProxySettings{Mode: "system"}
	case "当前项目代理":
		if p := a.selectedProject(); p != nil && p.Proxy != nil {
			cp := *p.Proxy
			return &cp
		}
	}
	return &model.ProxySettings{Mode: "direct"}
}

// updateThrottle is how often a startup check may run automatically.
const updateThrottle = 24 * time.Hour

// maybeAutoCheckUpdates runs a startup check when the setting is on and the
// last automatic check was at least updateThrottle ago. It is called once the
// window is ready and never blocks the UI.
func (a *app) maybeAutoCheckUpdates() {
	if !a.autoCheck {
		return
	}
	if !a.lastUpdateAt.IsZero() && time.Since(a.lastUpdateAt) < updateThrottle {
		return
	}
	a.checkForUpdates(false)
}

// checkForUpdates asks the update source for the newest release in the
// background. manual decides whether failures and results surface in the UI.
func (a *app) checkForUpdates(manual bool) {
	if a.updateChecking {
		return
	}
	a.updateChecking = true
	a.updateErr = ""
	if a.win != nil {
		a.win.Invalidate()
	}
	source := strings.TrimSpace(a.updateSource)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), updatecheck.Timeout)
		defer cancel()
		var m *updatecheck.Manifest
		var err error
		if source != "" {
			m, err = updatecheck.FetchManifest(ctx, source, nil)
		} else {
			m, err = updatecheck.FetchGitHub(ctx, updatecheck.DefaultRepo, nil)
		}
		mygo.RunOnMain(func() {
			a.applyUpdateResult(m, err, manual)
		})
	}()
}

// applyUpdateResult stores a finished check and reflects it in the UI. It runs
// on the main thread; tests call it directly.
func (a *app) applyUpdateResult(m *updatecheck.Manifest, err error, manual bool) {
	a.updateChecking = false
	a.lastUpdateAt = time.Now()
	if err != nil {
		a.updateErr = err.Error()
		if manual {
			a.errMsg = "检查更新失败：" + err.Error()
		}
	} else {
		a.updateErr = ""
		a.updateChecked = true
		a.updateResult = updatecheck.Evaluate(appVersion, m)
		if a.updateResult.HasUpdate {
			if manual {
				a.updateOpen = true
			} else {
				a.setStatus("发现新版本 " + a.updateResult.Latest + "，可在设置 › 关于 查看")
			}
		} else if manual {
			a.setStatus("已是最新版本")
		}
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

// updateStatusText is the one-line status shown beside the version in About.
func (a *app) updateStatusText() string {
	switch {
	case a.updateChecking:
		return "正在检查更新…"
	case a.updateErr != "":
		return "检查失败：" + a.updateErr
	case a.updateChecked && a.updateResult.HasUpdate:
		return "发现新版本 " + a.updateResult.Latest
	case a.updateChecked:
		return "已是最新版本（" + appVersion + "）"
	}
	return ""
}

// persistWSDL saves a parsed WSDL as a project in st, the store the import
// started in, with one service and one generated sample per operation.
func (a *app) persistWSDL(st *store.Store, res *wsdl.Result, fallbackName, source, projectSource string) {
	name := res.Name
	if name == "" {
		name = fallbackName
	}
	for i := range res.Operations {
		op := &res.Operations[i]
		if op.Template == "" {
			op.Template = op.Request
		}
		if len(op.Calls) == 0 {
			if call, ok := model.SeedCall(op); ok {
				op.Calls = []model.Call{call}
			}
		}
	}
	if name == "" {
		name = "WSDL 项目"
	}
	project := model.Project{
		Name:   name,
		Source: projectSource,
		Services: []model.Service{{
			Name:       name,
			Wsdl:       source,
			Operations: res.Operations,
		}},
	}
	if _, err := st.AddProject(project); err != nil {
		a.errMsg = "无法保存 WSDL 项目：" + err.Error()
		return
	}
	if st == a.st {
		a.reload()
		a.setStatus("已导入 WSDL：" + name)
	} else {
		a.setStatus("WSDL 已导入到原工作空间：" + name)
	}
}

// openProjectPage shows pid's project page in the main area: the project's
// counts, its host and its proxy settings. It replaces the request editor until
// a request is opened again.
func (a *app) openProjectPage(pid string) {
	if pid == "" {
		return
	}
	if a.renamingID != "" {
		a.cancelInlineRename()
	}
	a.selGroup = ""
	a.pid, a.sid, a.oid, a.cid = pid, "", "", ""
	a.projectPage = true
	a.loadProjectForms()
}

// loadProjectForms fills the project page's host and proxy drafts from the
// selected project.
func (a *app) loadProjectForms() {
	p := a.selectedProject()
	if p == nil {
		a.hostInput = ""
		return
	}
	a.hostInput = p.Host
	a.loadProxyForm(p)
}

// loadProxyForm fills the proxy form from p.
func (a *app) loadProxyForm(p *model.Project) {
	a.proxyModeSel, a.proxyTypeSel = "系统代理", "HTTP"
	a.proxyHost, a.proxyPort, a.proxyUser, a.proxyPass = "", "", "", ""
	if p == nil || p.Proxy == nil {
		return
	}
	switch p.Proxy.Mode {
	case "direct":
		a.proxyModeSel = "直连"
	case "custom":
		a.proxyModeSel = "自定义代理"
	default:
		a.proxyModeSel = "系统代理"
	}
	if p.Proxy.Type == "socks5" {
		a.proxyTypeSel = "SOCKS5"
	}
	a.proxyHost = p.Proxy.Host
	if p.Proxy.Port > 0 {
		a.proxyPort = strconv.Itoa(p.Proxy.Port)
	}
	a.proxyUser = p.Proxy.Username
	a.proxyPass = p.Proxy.Password
}

// updateProxy saves the proxy form on the selected project.
func (a *app) updateProxy() {
	p := a.selectedProject()
	if p == nil {
		a.errMsg = "请先选择一个项目"
		return
	}
	var cfg *model.ProxySettings
	switch a.proxyModeSel {
	case "直连":
		cfg = &model.ProxySettings{Mode: "direct"}
	case "自定义代理":
		port, _ := strconv.Atoi(strings.TrimSpace(a.proxyPort))
		typ := "http"
		if a.proxyTypeSel == "SOCKS5" {
			typ = "socks5"
		}
		cfg = &model.ProxySettings{
			Mode: "custom", Type: typ, Host: strings.TrimSpace(a.proxyHost),
			Port: port, Username: a.proxyUser, Password: a.proxyPass,
		}
	default:
		cfg = &model.ProxySettings{Mode: "system"}
	}
	if err := cfg.Validate(); err != nil {
		a.errMsg = "代理配置无效：" + err.Error()
		return
	}
	if err := a.st.UpdateProjectProxy(p.ID, cfg); err != nil {
		a.errMsg = "无法保存代理：" + err.Error()
		return
	}
	a.setStatus("代理设置已保存")
	a.reload()
}

// applyProjectHost validates and saves the project page's host draft.
func (a *app) applyProjectHost() {
	p := a.selectedProject()
	if p == nil {
		a.errMsg = "请先选择一个项目"
		return
	}
	host := strings.TrimSpace(a.hostInput)
	if err := model.ValidateHost(host); err != nil {
		a.errMsg = "Host 设置无效：" + err.Error()
		return
	}
	if err := a.st.UpdateProjectHost(p.ID, host); err != nil {
		a.errMsg = "无法保存 Host：" + err.Error()
		return
	}
	a.hostInput = model.NormalizeHost(host)
	a.setStatus("项目 Host 已保存")
	a.reload()
}

// ---- workspace management ----

func (a *app) switchWorkspace(id string) {
	if note := a.unsavedTabsNote("切换工作空间"); note != "" {
		a.askConfirm(note+"确定继续？", "切换", func() {
			a.doSwitchWorkspace(id)
		})
		return
	}
	a.doSwitchWorkspace(id)
}

func (a *app) doSwitchWorkspace(id string) {
	info, err := a.reg.Switch(id)
	if err != nil {
		a.errMsg = "无法切换工作空间：" + err.Error()
		return
	}
	a.st, a.info = a.reg.Active()
	a.clearSelection()
	a.reload()
	a.setStatus("已切换工作空间：" + info.Name)
}

func (a *app) createWorkspace(name string) {
	if note := a.unsavedTabsNote("新建工作空间"); note != "" {
		a.askConfirm(note+"确定继续？", "继续", func() {
			a.doCreateWorkspace(name)
		})
		return
	}
	a.doCreateWorkspace(name)
}

func (a *app) doCreateWorkspace(name string) {
	info, err := a.reg.Create(name)
	if err != nil {
		a.errMsg = "无法新建工作空间：" + err.Error()
		return
	}
	a.st, a.info = a.reg.Active()
	a.clearSelection()
	a.reload()
	a.setStatus("已新建工作空间：" + info.Name)
}

func (a *app) renameWorkspace(name string) {
	if _, err := a.reg.Rename(a.info.ID, name); err != nil {
		a.errMsg = "无法重命名工作空间：" + err.Error()
		return
	}
	a.info = a.reg.CurrentInfo()
	a.setStatus("工作空间已重命名")
}

func (a *app) deleteWorkspace() {
	text := "确定删除当前工作空间「" + a.info.Name + "」？\n工作空间文件会先备份到 trash。"
	if note := a.unsavedTabsNote("删除工作空间"); note != "" {
		text += "\n" + note
	}
	a.askConfirm(text, "删除", func() {
		// A request still in flight in this workspace must not write its
		// response back once the workspace is gone: cancel it, and mark the old
		// store closed so a response that already completed cannot recreate the
		// file.
		old := a.st
		a.cancelSend()
		if err := a.reg.Delete(a.info.ID); err != nil {
			a.errMsg = "无法删除工作空间：" + err.Error()
			return
		}
		old.Close()
		a.st, a.info = a.reg.Active()
		a.clearSelection()
		a.reload()
		a.setStatus("已删除工作空间")
	})
}

// exportWorkspace writes the active workspace as a project array.
func (a *app) exportWorkspace(path string) {
	projects := a.st.List()
	if !a.keepProxy {
		for i := range projects {
			projects[i].Proxy = nil
		}
	}
	// Response bodies now live in separate files beside the workspace; an export
	// never bundles them, so clear each saved body before writing the JSON.
	projects = stripResponseBodiesForExport(projects)
	data, err := json.MarshalIndent(projects, "", "  ")
	if err != nil {
		a.errMsg = "无法导出：" + err.Error()
		return
	}
	if err := fileutil.WriteAtomic(path, data, 0o644); err != nil {
		a.errMsg = "无法写出文件：" + err.Error()
		return
	}
	a.setStatus("已导出工作空间：" + filepath.Base(path))
}

// stripResponseBodiesForExport clears every saved response's body, so an
// exported workspace carries no response body. The metadata (status, headers,
// size) is kept. projects must be a copy the caller owns.
func stripResponseBodiesForExport(projects []model.Project) []model.Project {
	clear := func(c *model.Call) {
		if c.Response == nil || c.Response.Body == "" {
			return
		}
		r := *c.Response
		r.Body = ""
		c.Response = &r
	}
	for pi := range projects {
		p := &projects[pi]
		for ci := range p.Calls {
			clear(&p.Calls[ci])
		}
		for si := range p.Services {
			for oi := range p.Services[si].Operations {
				op := &p.Services[si].Operations[oi]
				for ci := range op.Calls {
					clear(&op.Calls[ci])
				}
			}
		}
	}
	return projects
}

// importWorkspaceNamed imports with an explicit workspace name.
func (a *app) importWorkspaceNamed(path, name string) {
	if note := a.unsavedTabsNote("导入工作空间"); note != "" {
		a.askConfirm(note+"确定继续？", "导入", func() {
			a.doImportWorkspace(path, name)
		})
		return
	}
	a.doImportWorkspace(path, name)
}

func (a *app) doImportWorkspace(path, name string) {
	data, err := readFileLimited(path, maxImportBytes)
	if err != nil {
		a.errMsg = "无法读取文件：" + err.Error()
		return
	}
	var projects []model.Project
	if err := json.Unmarshal(fileutil.StripBOM(data), &projects); err != nil {
		a.errMsg = "不是有效的工作空间 JSON：" + err.Error()
		return
	}
	if strings.TrimSpace(name) == "" {
		name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	if _, err := a.reg.Import(name, projects); err != nil {
		a.errMsg = "无法导入工作空间：" + err.Error()
		return
	}
	a.st, a.info = a.reg.Active()
	a.clearSelection()
	a.reload()
	a.setStatus("已导入工作空间：" + name)
}
