package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui/editor"

	"soapgo/internal/fileutil"
	"soapgo/internal/model"
	"soapgo/internal/store"
	"soapgo/internal/textfmt"
	"soapgo/internal/transport"
)

// buildSendRequest assembles the payload the transport sends: project headers,
// sample headers, the method, content type, auth header and the editor body.
func (a *app) buildSendRequest() (model.SendRequest, *model.ProxySettings, error) {
	p, _, _, c := a.targetCall()
	if p == nil || c == nil {
		return model.SendRequest{}, nil, fmt.Errorf("请先选择一个请求")
	}
	endpoint := strings.TrimSpace(a.endpoint)
	// A relative endpoint is appended to the project's host; a full address is
	// sent as typed.
	url := model.JoinProjectURL(p.Host, endpoint)
	if err := model.ValidateEndpoint(url); err != nil {
		if !model.EndpointAbsolute(endpoint) && strings.TrimSpace(p.Host) == "" {
			return model.SendRequest{}, nil, fmt.Errorf("接口地址不是完整地址：请填写 http(s) 开头的地址，或在项目页面设置 Host")
		}
		return model.SendRequest{}, nil, err
	}
	kind := a.reqKind
	if kind != model.KindSOAP && kind != model.KindHTTP {
		kind = c.KindOrDefault(model.KindHTTP)
	}
	method := model.EffectiveMethod(kind, a.method)

	body, contentType, filePath := "", "", ""
	if kind == model.KindHTTP && model.MethodHasBody(method) && a.requestBodyType(kind) == model.BodyBinary {
		// Leave the read to the sending goroutine: only the path travels here.
		path := strings.TrimSpace(a.bodyFile)
		if path == "" {
			return model.SendRequest{}, nil, fmt.Errorf("请选择要上传的文件")
		}
		filePath = path
		contentType = strings.TrimSpace(a.contentType)
		if contentType == "" {
			contentType = "application/octet-stream"
		}
	} else {
		var err error
		body, contentType, err = a.requestBody(kind, method)
		if err != nil {
			return model.SendRequest{}, nil, err
		}
	}
	// The one merged header set shared by send, preview and curl. A bodyless GET
	// carries no Content-Type because contentType is empty.
	hdrs := a.mergedRequestHeaders(p.Headers, kind, a.action, contentType)
	headerList := make([]model.Header, 0, len(hdrs))
	for k, v := range hdrs {
		headerList = append(headerList, model.Header{Name: k, Value: v})
	}
	if err := model.ValidateHeaders(headerList); err != nil {
		return model.SendRequest{}, nil, fmt.Errorf("请求头无效：%w", err)
	}

	req := model.SendRequest{
		ProjectID:   p.ID,
		URL:         url,
		Method:      method,
		Headers:     hdrs,
		Body:        body,
		ContentType: contentType,
		TimeoutMS:   parseTimeout(a.timeout),
		FilePath:    filePath,
	}
	var proxy *model.ProxySettings
	if p.Proxy != nil {
		proxy = p.Proxy
	}
	return req, proxy, nil
}

// mergedRequestHeaders merges the project default headers and the sample's own
// headers (sample wins on a name clash), then adds the SOAPAction, the body's
// Content-Type and the authentication header. It is the single place the send,
// the request preview and curl build their header set, so the three agree.
func (a *app) mergedRequestHeaders(projHeaders []model.Header, kind, action, contentType string) map[string]string {
	hdrs := map[string]string{}
	for _, h := range projHeaders {
		if h.Name != "" {
			hdrs[h.Name] = h.Value
		}
	}
	for _, h := range a.headers {
		if h.Name != "" {
			hdrs[h.Name] = h.Value
		}
	}
	if kind == model.KindSOAP && action != "" {
		hdrs["SOAPAction"] = action
	}
	if contentType != "" {
		hdrs["Content-Type"] = contentType
	}
	if h := a.auth.modelAuth().Authorization(); h != "" {
		hdrs["Authorization"] = h
	}
	return hdrs
}

// readBinaryBody reads a binary request body, caching the last file read so the
// request preview does not re-read it on every switch. A change of size or
// modification time invalidates the cache.
func (a *app) readBinaryBody(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("无法读取文件：%w", err)
	}
	if info.Size() > maxUploadBytes {
		return "", fmt.Errorf("文件超过 %d MB 上限", maxUploadBytes>>20)
	}
	if a.binCachePath == path && a.binCacheSize == info.Size() && a.binCacheMod.Equal(info.ModTime()) {
		return a.binCacheData, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("无法读取文件：%w", err)
	}
	a.binCachePath, a.binCacheSize, a.binCacheMod = path, info.Size(), info.ModTime()
	a.binCacheData = string(data)
	return a.binCacheData, nil
}

// clearBinaryCache drops the cached binary body, so an upload of up to 256 MB
// does not stay resident after its tab is closed or the workspace changes.
func (a *app) clearBinaryCache() {
	a.binCachePath = ""
	a.binCacheSize = 0
	a.binCacheMod = time.Time{}
	a.binCacheData = ""
}

// requestBodyType returns the effective body shape of the form, inferring it
// from the content type and body text when the user did not pick one.
func (a *app) requestBodyType(kind string) string {
	if kind == model.KindSOAP {
		return ""
	}
	bt := a.bodyType
	if bt == "" {
		bt = model.InferBodyType(a.contentType, a.xmlEd.Buffer.String())
	}
	return bt
}

// requestBody resolves the request body and its content type from the form's
// body type and method.
func (a *app) requestBody(kind, method string) (body, contentType string, err error) {
	if kind == model.KindSOAP {
		ct := strings.TrimSpace(a.contentType)
		if ct == "" {
			ct = model.DefaultContentType(kind)
		}
		return a.xmlEd.Buffer.String(), ct, nil
	}
	bt := a.requestBodyType(kind)
	// A method without a body (GET/HEAD) or an explicit "No Body" sends nothing
	// and carries no content type.
	if bt == model.BodyNone || !model.MethodHasBody(method) {
		return "", "", nil
	}
	switch bt {
	case model.BodyURLEncoded:
		return encodeForm(a.bodyFields), "application/x-www-form-urlencoded", nil
	case model.BodyMultipart:
		b, ct, berr := buildMultipart(a.bodyFields)
		if berr != nil {
			return "", "", berr
		}
		return b, ct, nil
	case model.BodyBinary:
		if strings.TrimSpace(a.bodyFile) == "" {
			return "", "", fmt.Errorf("请选择要上传的文件")
		}
		data, rerr := a.readBinaryBody(a.bodyFile)
		if rerr != nil {
			return "", "", rerr
		}
		ct := strings.TrimSpace(a.contentType)
		if ct == "" {
			ct = "application/octet-stream"
		}
		return data, ct, nil
	default: // text-edited bodies: json / xml / text
		ct := strings.TrimSpace(a.contentType)
		if ct == "" {
			ct = model.BodyTypeContentType(bt)
		}
		return a.xmlEd.Buffer.String(), ct, nil
	}
}

// encodeForm renders name/value pairs as an application/x-www-form-urlencoded
// body.
func encodeForm(fields []bodyField) string {
	var parts []string
	for _, f := range fields {
		if f.Name == "" && f.Value == "" {
			continue
		}
		parts = append(parts, url.QueryEscape(f.Name)+"="+url.QueryEscape(f.Value))
	}
	return strings.Join(parts, "&")
}

// Limits for files read into memory: imported definitions are small, uploads
// can be larger but still must not exhaust memory.
const (
	maxImportBytes = 64 << 20
	maxUploadBytes = 256 << 20
)

// readFileLimited reads path after checking its size, so a huge file fails with
// a clear message instead of allocating until the process struggles.
func readFileLimited(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("文件超过 %d MB 上限", limit>>20)
	}
	return os.ReadFile(path)
}

// buildMultipart renders name/value pairs as a multipart/form-data body and the
// matching Content-Type. A random boundary per request keeps a field value that
// happens to contain a boundary-looking line from splitting the body.
func buildMultipart(fields []bodyField) (body, contentType string, err error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, f := range fields {
		if f.Name == "" {
			continue
		}
		if f.Type == "file" {
			path := strings.TrimSpace(f.Value)
			if path == "" {
				return "", "", fmt.Errorf("字段「%s」未选择文件", f.Name)
			}
			data, rerr := readFileLimited(path, maxUploadBytes)
			if rerr != nil {
				return "", "", fmt.Errorf("无法读取文件 %s：%w", filepath.Base(path), rerr)
			}
			filename := filepath.Base(path)
			ct := mime.TypeByExtension(filepath.Ext(path))
			if ct == "" {
				ct = "application/octet-stream"
			}
			h := make(textproto.MIMEHeader)
			h.Set("Content-Disposition", `form-data; name="`+quoteMultipart(f.Name)+
				`"; filename="`+quoteMultipart(filename)+`"`)
			h.Set("Content-Type", ct)
			part, werr := w.CreatePart(h)
			if werr != nil {
				return "", "", werr
			}
			if _, werr := part.Write(data); werr != nil {
				return "", "", werr
			}
			continue
		}
		part, werr := w.CreateFormField(f.Name)
		if werr != nil {
			return "", "", werr
		}
		if _, werr := io.WriteString(part, f.Value); werr != nil {
			return "", "", werr
		}
	}
	if err := w.Close(); err != nil {
		return "", "", err
	}
	return buf.String(), w.FormDataContentType(), nil
}

// quoteMultipart escapes a multipart header parameter the way the stdlib does.
func quoteMultipart(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

// formatBody pretty-prints the request body: JSON when the request is JSON,
// otherwise XML.
func (a *app) formatBody() {
	if a.isJSONRequest() {
		out, err := textfmt.FormatJSON(a.xmlEd.Buffer.String())
		if err != nil {
			a.errMsg = "无法格式化：" + err.Error()
			return
		}
		a.xmlEd.Buffer.Reset(out)
		return
	}
	out, err := textfmt.FormatXML(a.xmlEd.Buffer.String())
	if err != nil {
		a.errMsg = "无法格式化：" + err.Error()
		return
	}
	a.xmlEd.Buffer.Reset(out)
}

// minifyBody removes structural whitespace: JSON when the request is JSON,
// otherwise XML.
func (a *app) minifyBody() {
	if a.isJSONRequest() {
		out, err := textfmt.MinifyJSON(a.xmlEd.Buffer.String())
		if err != nil {
			a.errMsg = "无法压缩：" + err.Error()
			return
		}
		a.xmlEd.Buffer.Reset(out)
		return
	}
	out, err := textfmt.MinifyXML(a.xmlEd.Buffer.String())
	if err != nil {
		a.errMsg = "无法压缩：" + err.Error()
		return
	}
	a.xmlEd.Buffer.Reset(out)
}

// copyCurl puts an equivalent curl command on the clipboard.
func (a *app) copyCurl() {
	cmd, err := a.curlCommand()
	if err != nil {
		a.errMsg = "无法生成 curl：" + err.Error()
		return
	}
	mygo.Clipboard.WriteText(cmd)
	a.setStatus("curl 已复制")
}

// curlCommand builds the curl command for the current request. A multipart body
// becomes -F fields and a binary body --data-binary @path, so file bytes are
// never pasted into the command; other bodies go through requestBody as before.
func (a *app) curlCommand() (string, error) {
	kind := a.reqKind
	method := model.EffectiveMethod(kind, a.method)
	bt := a.requestBodyType(kind)
	multipart := kind != model.KindSOAP && bt == model.BodyMultipart
	binary := kind != model.KindSOAP && bt == model.BodyBinary
	body, contentType := "", ""
	if !multipart && !binary {
		var err error
		body, contentType, err = a.requestBody(kind, method)
		if err != nil {
			body = a.xmlEd.Buffer.String()
			contentType = strings.TrimSpace(a.contentType)
		}
	} else if binary {
		// Validate the path here so a missing file fails before anything is built.
		if strings.TrimSpace(a.bodyFile) == "" {
			return "", fmt.Errorf("请选择要上传的文件")
		}
		contentType = strings.TrimSpace(a.contentType)
		if contentType == "" {
			contentType = "application/octet-stream"
		}
	}
	// Copy the address the request actually goes to, so a relative endpoint
	// carries the project host it is joined to.
	url := model.JoinProjectURL(a.selectedProjectHost(), a.endpoint)
	hdrs := a.mergedRequestHeaders(a.projHeaders, kind, a.action, contentType)
	var b strings.Builder
	b.WriteString("curl -X " + method + " " + shellQuote(url))
	keys := make([]string, 0, len(hdrs))
	for k := range hdrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(" \\\n  -H " + shellQuote(k+": "+hdrs[k]))
	}
	if binary {
		// curl reads the file itself; the command stays short and pasteable.
		b.WriteString(" \\\n  --data-binary " + shellQuote("@"+strings.TrimSpace(a.bodyFile)))
	}
	switch {
	case multipart:
		for _, f := range a.bodyFields {
			name := strings.TrimSpace(f.Name)
			if name == "" {
				continue
			}
			if f.Type == "file" {
				path := strings.TrimSpace(f.Value)
				if path == "" {
					return "", fmt.Errorf("字段「%s」未选择文件", f.Name)
				}
				b.WriteString(" \\\n  -F " + shellQuote(name+"=@"+path))
			} else {
				b.WriteString(" \\\n  -F " + shellQuote(name+"="+f.Value))
			}
		}
	case !binary && strings.TrimSpace(body) != "":
		b.WriteString(" \\\n  --data-binary " + shellQuote(body))
	}
	return b.String(), nil
}

// persistResponse stores a sent response with its sample, so reopening it shows
// the last response without sending again.
func (a *app) persistResponse(pid, sid, oid, cid string, resp model.SendResponse) {
	a.persistResponseTo(a.st, pid, sid, oid, cid, resp)
}

// persistResponseTo saves a response in st, the store the send started in. A
// workspace switch while the request is in flight must not move the result into
// the newly active store.
func (a *app) persistResponseTo(st *store.Store, pid, sid, oid, cid string, resp model.SendResponse) {
	if resp.Error != "" {
		return
	}
	saved := &model.SavedResponse{
		Status:     resp.Status,
		StatusText: resp.StatusText,
		Headers:    resp.Headers,
		Body:       resp.Body,
		DurationMS: resp.DurationMS,
		Size:       resp.Size,
		Truncated:  resp.Truncated,
	}
	if err := storeSaveResponse(st, pid, sid, oid, cid, saved); err != nil {
		if st == a.st {
			a.errMsg = "无法保存响应：" + err.Error()
		}
		return
	}
	if st == a.st {
		a.reload()
	}
}

// storeSaveResponse routes a saved response to the right store method: an
// operation sample (sid set) or a native project request (sid empty).
func storeSaveResponse(st *store.Store, pid, sid, oid, cid string, saved *model.SavedResponse) error {
	if sid != "" {
		return st.UpdateCallResponse(pid, sid, oid, cid, saved)
	}
	return st.UpdateProjectCallResponse(pid, cid, saved)
}

// sendRequest runs the request in a goroutine, so a slow server cannot freeze
// the window while the request is in flight.
func (a *app) sendRequest() {
	if a.sending || a.projectPage {
		// Nothing to send while the project page is shown.
		return
	}
	req, proxy, err := a.buildSendRequest()
	if err != nil {
		a.errMsg = err.Error()
		return
	}
	// Remember which sample and which store this send belongs to: the auto-save
	// must land on them even if the user opens another sample or switches
	// workspace while the request is in flight.
	pid, sid, oid, cid := a.pid, a.sid, a.oid, a.cid
	st := a.st
	key := a.activeTabKey()
	if key == "" {
		key = callKey(pid, sid, oid, cid)
	}
	a.sentPreviews[key] = a.sentPreviewText(req)
	ctx, cancel := context.WithCancel(context.Background())
	a.sendCancel = cancel
	a.sending = true
	a.errMsg = ""
	a.setStickyStatus("发送中…")
	go func() {
		resp := transport.SendContext(ctx, req, proxy)
		mygo.RunOnMain(func() {
			a.sending = false
			a.sendCancel = nil
			// Only show the response under the sample it was sent for; if the
			// user switched while it was in flight, keep their current view and
			// still save the result with the original sample.
			sameSample := a.responseSameSample(key, pid, sid, oid, cid)
			if sameSample {
				a.hasResp = true
				a.resp = resp
				switch {
				case resp.Error == "已取消":
					a.errMsg = ""
					a.setStatus("已取消")
				case resp.Error != "":
					a.errMsg = "无法发送请求：" + friendlySendError(resp.Error)
					a.setStatus("")
				default:
					a.setStatus(fmt.Sprintf("%d %s · %d ms · %s", resp.Status, resp.StatusText, resp.DurationMS, humanSize(resp.Size)))
				}
				a.syncResponse()
			} else {
				switch {
				case resp.Error == "已取消":
					a.setStatus("后台请求已取消")
				case resp.Error != "":
					a.errMsg = "后台请求无法完成：" + friendlySendError(resp.Error)
				default:
					a.setStatus(fmt.Sprintf("后台请求完成：%d %s · %d ms", resp.Status, resp.StatusText, resp.DurationMS))
				}
			}
			a.persistResponseTo(st, pid, sid, oid, cid, resp)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// applyWindowButtons makes the native window controls readable on the
// custom title bar: light glyphs on the dark theme, dark ones on the light.
func (a *app) applyWindowButtons() {
	if a.win == nil {
		return
	}
	if a.dark {
		a.win.SetWindowButtonsTheme(mygo.ThemeDark)
	} else {
		a.win.SetWindowButtonsTheme(mygo.ThemeLight)
	}
}

// cancelSend aborts the request in flight, if any.
func (a *app) cancelSend() {
	if !a.sending || a.sendCancel == nil {
		return
	}
	a.sendCancel()
	a.setStickyStatus("正在取消…")
}

// syncResponse writes the response body into the read-only editor.
func (a *app) syncResponse() {
	text := a.responseText()
	file := "response.xml"
	switch a.respTab {
	case 2, 3: // the request preview and the headers are plain text
		file = "response.txt"
	default:
		if a.responseIsJSON() {
			file = "response.json"
		}
	}
	a.respEd.Buffer.Reset(text)
	a.respEd.Buffer.SetLanguage(editor.LanguageForText(file, text))
}

// normalizeTimeout rewrites the timeout input to the seconds actually used.
func (a *app) normalizeTimeout() {
	if s := formatTimeout(parseTimeout(a.timeout)); a.timeout != s {
		a.timeout = s
	}
}

// responseIsJSON reports whether the response body should be treated as JSON:
// its Content-Type says so, or, without one, its body is written as JSON.
func (a *app) responseIsJSON() bool {
	if !a.hasResp || a.resp.Error != "" {
		return false
	}
	ct := strings.ToLower(a.responseContentType())
	if strings.Contains(ct, "json") {
		return true
	}
	if strings.Contains(ct, "xml") {
		return false
	}
	body := strings.TrimSpace(a.resp.Body)
	return strings.HasPrefix(body, "{") || strings.HasPrefix(body, "[")
}

// responseContentType returns the response's Content-Type header, if any.
func (a *app) responseContentType() string {
	for k, v := range a.resp.Headers {
		if strings.EqualFold(strings.TrimSpace(k), "Content-Type") {
			return v
		}
	}
	return ""
}

// friendlySendError explains a transport error in terms a user can act on,
// keeping the original text for errors it does not recognize.
func friendlySendError(msg string) string {
	low := strings.ToLower(msg)
	switch {
	case strings.Contains(low, "no such host"), strings.Contains(low, "name resolution"),
		strings.Contains(low, "dns"), strings.Contains(low, "lookup"):
		return "无法解析服务器地址，请检查域名和网络"
	case strings.Contains(low, "connection refused"):
		return "服务器拒绝连接，请确认地址和端口"
	case strings.Contains(low, "timeout"), strings.Contains(low, "deadline exceeded"),
		strings.Contains(low, "超时"):
		return "请求超时，可调大超时时间或检查网络"
	case strings.Contains(low, "certificate"), strings.Contains(low, "tls"),
		strings.Contains(low, "x509"):
		return "TLS 证书校验失败，请检查证书或代理设置"
	case strings.Contains(low, "eof"), strings.Contains(low, "connection reset"):
		return "服务器提前关闭了连接"
	default:
		return msg
	}
}

func (a *app) responseText() string {
	if !a.hasResp {
		return ""
	}
	if a.resp.Error != "" && a.resp.Status == 0 {
		return a.resp.Error
	}
	switch a.respTab {
	case 1: // 原始
		return a.resp.Body
	case 2: // 请求
		if key := a.activeTabKey(); key != "" {
			if sent, ok := a.sentPreviews[key]; ok && sent != "" {
				return sent
			}
		}
		return requestPreview(a)
	case 3: // Headers
		return headerLines(a.resp.Headers)
	default: // 格式化
		if a.responseIsJSON() {
			return textfmt.PrettyJSON(a.resp.Body)
		}
		return textfmt.PrettyXML(a.resp.Body)
	}
}

// saveResponseFile asks where to save the last response body and writes it
// atomically, so a truncated 16 MB response does not have to be copied by hand.
func (a *app) saveResponseFile() {
	if !a.hasResp || (a.resp.Error != "" && a.resp.Status == 0) {
		return
	}
	ext := ".txt"
	switch {
	case a.responseIsJSON():
		ext = ".json"
	case strings.Contains(strings.ToLower(a.resp.Headers["Content-Type"]), "xml"):
		ext = ".xml"
	}
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent: a.win, Title: "保存响应", DefaultPath: "response" + ext,
		Filters: []mygo.FileFilter{{Name: "所有文件", Extensions: []string{"*"}}},
	})
	if err != nil || path == "" {
		return
	}
	if err := a.saveResponseTo(path); err != nil {
		a.setStatus("无法保存响应：" + err.Error())
		return
	}
	a.setStatus("响应已保存：" + filepath.Base(path))
}

// saveResponseTo writes the response body to path, through a temp file and a
// rename so an interrupted write leaves no half file.
func (a *app) saveResponseTo(path string) error {
	return fileutil.WriteAtomic(path, []byte(a.resp.Body), 0o644)
}

// headerLines renders headers in a stable order, as map iteration is random
// and would shuffle the Headers tab on every sync.
func headerLines(headers map[string]string) string {
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		// Repeated headers are stored with their values joined by newlines, so
		// print each value as its own header line.
		for _, v := range strings.Split(headers[k], "\n") {
			b.WriteString(k + ": " + v + "\n")
		}
	}
	return b.String()
}

// sentPreviewText renders exactly what was handed to the transport, masking
// sensitive header values when the user asked for that.
func (a *app) sentPreviewText(req model.SendRequest) string {
	hdrs := make(map[string]string, len(req.Headers))
	for k, v := range req.Headers {
		if a.maskSecrets && isSensitiveName(k) {
			v = "••••••"
		}
		hdrs[k] = v
	}
	if req.ContentType != "" && hdrs["Content-Type"] == "" {
		hdrs["Content-Type"] = req.ContentType
	}
	method := req.Method
	if method == "" {
		method = "POST"
	}
	body := req.Body
	if req.FilePath != "" {
		body = "<文件：" + req.FilePath + ">"
	}
	var b strings.Builder
	b.WriteString(method + " " + req.URL + " HTTP/1.1\n")
	b.WriteString(headerLines(hdrs))
	b.WriteString("\n")
	b.WriteString(body)
	return b.String()
}

func requestPreview(a *app) string {
	kind := a.reqKind
	method := model.EffectiveMethod(kind, a.method)
	body, contentType, err := a.requestBody(kind, method)
	if err != nil {
		body = a.xmlEd.Buffer.String()
		contentType = strings.TrimSpace(a.contentType)
	}
	hdrs := a.mergedRequestHeaders(a.projHeaders, kind, a.action, contentType)
	if a.maskSecrets {
		for k := range hdrs {
			if isSensitiveName(k) {
				hdrs[k] = "••••••"
			}
		}
	}
	var b strings.Builder
	b.WriteString(method + " " + a.endpoint + " HTTP/1.1\n")
	b.WriteString(headerLines(hdrs))
	b.WriteString("\n")
	b.WriteString(body)
	return b.String()
}

// responseSameSample reports whether a completed send for key and the given ids
// should be shown in the current editor. The editor shows the active tab, so
// when a tab is open that tab's key decides: clicking a folder/service node
// while a request is in flight must not hide the response of the still-open tab.
func (a *app) responseSameSample(key, pid, sid, oid, cid string) bool {
	if at := a.activeTabKey(); at != "" {
		return at == key
	}
	return a.pid == pid && a.sid == sid && a.oid == oid && a.cid == cid
}
