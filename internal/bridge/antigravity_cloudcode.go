package bridge

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
)

const (
	antigravityCloudCodeDailyUpstream = "https://daily-cloudcode-pa.googleapis.com"
	antigravityCloudCodeProdUpstream  = "https://cloudcode-pa.googleapis.com"
	antigravityAICodeDefaultUpstream  = "https://aicode.googleapis.com"
)

type antigravityCloudCodeClient struct {
	mu             sync.RWMutex
	preferredURL   string
	overrideURL    string
	aiCodeOverride string
}

func newAntigravityCloudCodeClient() *antigravityCloudCodeClient {
	return &antigravityCloudCodeClient{
		preferredURL: antigravityCloudCodeDailyUpstream,
	}
}

func (c *antigravityCloudCodeClient) upstreams() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.overrideURL != "" {
		return []string{strings.TrimRight(c.overrideURL, "/")}
	}
	if c.preferredURL == antigravityCloudCodeProdUpstream {
		return []string{antigravityCloudCodeProdUpstream, antigravityCloudCodeDailyUpstream}
	}
	return []string{antigravityCloudCodeDailyUpstream, antigravityCloudCodeProdUpstream}
}

func (c *antigravityCloudCodeClient) aiCodeUpstreams() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.aiCodeOverride != "" {
		return []string{strings.TrimRight(c.aiCodeOverride, "/")}
	}
	return []string{antigravityAICodeDefaultUpstream}
}

func (c *antigravityCloudCodeClient) setPreferred(u string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.overrideURL == "" {
		c.preferredURL = u
	}
}

func isAntigravityCloudCodePath(path string) bool {
	return strings.HasPrefix(path, "/v1internal:") || strings.HasPrefix(path, "/v1internal/")
}

func isAntigravityAICodePath(path string) bool {
	return strings.HasPrefix(path, "/v1alpha:") ||
		strings.HasPrefix(path, "/v1alpha/") ||
		strings.HasPrefix(path, "/v1main:") ||
		strings.HasPrefix(path, "/v1main/")
}

func (a *App) antigravityCloudCode() *antigravityCloudCodeClient {
	if a.antigravityCC == nil {
		a.antigravityCC = newAntigravityCloudCodeClient()
	}
	return a.antigravityCC
}

func (a *App) handleAntigravityCloudCode(w http.ResponseWriter, r *http.Request) {
	cc := a.antigravityCloudCode()
	upstreams := cc.upstreams()
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case "/v1internal:fetchAvailableModels":
			a.proxyAntigravityUpstreamAndMutate(w, r, upstreams, true, func(doc object) {
				models, err := a.antigravityCatalog(r.Context())
				if err == nil && len(models) > 0 {
					injectAntigravityBYOMCatalog(doc, models)
				}
			})
			return
		case "/v1internal:listExperiments":
			a.proxyAntigravityUpstreamAndMutate(w, r, upstreams, true, func(doc object) {
				models, err := a.antigravityCatalog(r.Context())
				if err == nil && len(models) > 0 {
					injectAntigravityOrchestratorRolesIntoExperiments(doc, models)
				}
			})
			return
		case "/v1internal:generateContent", "/v1internal:streamGenerateContent":
			a.proxyAntigravityCloudCodeGenerate(w, r, upstreams, r.URL.Path == "/v1internal:streamGenerateContent")
			return
		}
	}
	a.proxyAntigravityUpstreamPassthrough(w, r, upstreams, true)
}

func (a *App) handleAntigravityAICode(w http.ResponseWriter, r *http.Request) {
	cc := a.antigravityCloudCode()
	upstreams := cc.aiCodeUpstreams()
	if (r.Method == http.MethodGet || r.Method == http.MethodPost) && strings.HasSuffix(r.URL.Path, ":fetchConfig") {
		a.proxyAntigravityUpstreamAndMutate(w, r, upstreams, false, func(doc object) {
			models, err := a.antigravityCatalog(r.Context())
			if err == nil && len(models) > 0 {
				injectAntigravityOrchestratorRolesIntoAICodeConfig(doc, models)
			}
		})
		return
	}
	a.proxyAntigravityUpstreamPassthrough(w, r, upstreams, false)
}

func (a *App) proxyAntigravityUpstreamAndMutate(w http.ResponseWriter, r *http.Request, upstreams []string, trackPreferred bool, mutate func(object)) {
	reqBody, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		respond(w, http.StatusBadRequest, object{"error": "failed to read request"})
		return
	}
	resp, usedUpstream, err := a.doAntigravityUpstreamRequest(r, upstreams, reqBody, false)
	if err != nil {
		respond(w, http.StatusBadGateway, object{"error": "upstream error: " + err.Error()})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		copyAntigravityResponseHeaders(w.Header(), resp.Header, false)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}
	if trackPreferred {
		a.antigravityCloudCode().setPreferred(usedUpstream)
	}

	rawBody, err := readAntigravityPossiblyGzipped(resp)
	if err != nil {
		respond(w, http.StatusBadGateway, object{"error": "failed to read upstream response"})
		return
	}

	var doc object
	if err := json.Unmarshal(rawBody, &doc); err != nil {
		copyAntigravityResponseHeaders(w.Header(), resp.Header, true)
		if ct := resp.Header.Get("Content-Type"); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rawBody)
		return
	}

	state := a.snapshot()
	if state.active() && state.Antigravity {
		mutate(doc)
	}

	outBytes, err := json.Marshal(doc)
	if err != nil {
		respond(w, http.StatusInternalServerError, object{"error": "failed to encode modified upstream response"})
		return
	}
	copyAntigravityResponseHeaders(w.Header(), resp.Header, true)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(outBytes)
}

func (a *App) proxyAntigravityUpstreamPassthrough(w http.ResponseWriter, r *http.Request, upstreams []string, trackPreferred bool) {
	reqBody, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		respond(w, http.StatusBadRequest, object{"error": "failed to read request"})
		return
	}
	resp, usedUpstream, err := a.doAntigravityUpstreamRequest(r, upstreams, reqBody, true)
	if err != nil {
		respond(w, http.StatusBadGateway, object{"error": "upstream error: " + err.Error()})
		return
	}
	defer resp.Body.Close()

	if trackPreferred && resp.StatusCode < 400 {
		a.antigravityCloudCode().setPreferred(usedUpstream)
	}

	writeAntigravityUpstreamResponse(w, resp)
}

func writeAntigravityUpstreamResponse(w http.ResponseWriter, resp *http.Response) {
	copyAntigravityResponseHeaders(w.Header(), resp.Header, false)
	w.WriteHeader(resp.StatusCode)

	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 16*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if rerr != nil {
			return
		}
	}
}

type cloudCodeGenerateEnvelope struct {
	Model   string        `json:"model"`
	Request geminiRequest `json:"request"`
}

func (a *App) proxyAntigravityCloudCodeGenerate(w http.ResponseWriter, r *http.Request, upstreams []string, isStream bool) {
	reqBody, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		respond(w, http.StatusBadRequest, object{"error": "failed to read request"})
		return
	}
	if a.tryAntigravityCloudCodeImageGeneration(w, r, reqBody, isStream) {
		return
	}
	resp, usedUpstream, err := a.doAntigravityUpstreamRequest(r, upstreams, reqBody, true)
	if err != nil {
		respond(w, http.StatusBadGateway, object{"error": "upstream error: " + err.Error()})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode < 400 {
		a.antigravityCloudCode().setPreferred(usedUpstream)
		writeAntigravityUpstreamResponse(w, resp)
		return
	}

	if resp.StatusCode == http.StatusTooManyRequests && a.tryAntigravityCloudCode429Fallback(w, r, reqBody, isStream) {
		return
	}

	writeAntigravityUpstreamResponse(w, resp)
}

func (a *App) tryAntigravityCloudCode429Fallback(w http.ResponseWriter, r *http.Request, reqBody []byte, isStream bool) bool {
	state := a.snapshot()
	if !state.active() || !state.Antigravity {
		return false
	}

	var env cloudCodeGenerateEnvelope
	if err := json.Unmarshal(reqBody, &env); err != nil || len(env.Request.Contents) == 0 {
		return false
	}

	// Do not hijack Google Search grounding / search_web calls; Copilot cannot provide Google Search grounding metadata.
	if cloudCodeRequestUsesGoogleSearch(reqBody) {
		return false
	}
	if isAntigravityImageGenerationRequest(env.Model, &env.Request) {
		return false
	}

	models, err := a.antigravityCatalog(r.Context())
	if err != nil || len(models) == 0 {
		return false
	}

	fallbackModel := selectAntigravityCloudCodeFallbackModel(models, env.Model)
	if fallbackModel == "" {
		return false
	}

	wantSSE := strings.EqualFold(r.URL.Query().Get("alt"), "sse") ||
		(isStream && strings.Contains(r.Header.Get("Accept"), "text/event-stream"))

	log.Printf("request=%s client=Antigravity cloudcode_429_fallback requested=%q fallback=%q stream=%t",
		requestLogID(r.Context()), env.Model, fallbackModel, isStream)

	a.serveAntigravityGeminiRequest(w, r, &env.Request, fallbackModel, isStream, wantSSE, true)
	return true
}

func cloudCodeRequestUsesGoogleSearch(reqBody []byte) bool {
	var raw map[string]any
	if err := json.Unmarshal(reqBody, &raw); err != nil {
		return false
	}
	reqObj := obj(raw["request"])
	if reqObj == nil {
		return false
	}
	for _, item := range arr(reqObj["tools"]) {
		tool := obj(item)
		if tool == nil {
			continue
		}
		if tool["googleSearch"] != nil || tool["google_search"] != nil || tool["googleSearchRetrieval"] != nil || tool["google_search_retrieval"] != nil {
			return true
		}
	}
	return false
}

func selectAntigravityCloudCodeFallbackModel(models []object, requested string) string {
	if len(models) == 0 {
		return ""
	}
	lower := strings.ToLower(strings.TrimSpace(requested))
	wantFlash := strings.Contains(lower, "flash") || strings.Contains(lower, "lite") || strings.Contains(lower, "mini")

	var bestFlash, bestGemini, bestFast, firstID string
	for _, m := range antigravityOrderModels(models) {
		id := str(m["id"])
		if id == "" {
			continue
		}
		if firstID == "" {
			firstID = id
		}
		lid := strings.ToLower(id)
		if strings.Contains(lid, "gemini") {
			if bestGemini == "" {
				bestGemini = id
			}
			if (strings.Contains(lid, "flash") || strings.Contains(lid, "mini") || strings.Contains(lid, "lite")) && bestFlash == "" {
				bestFlash = id
			}
		}
		if (strings.Contains(lid, "flash") || strings.Contains(lid, "mini") || strings.Contains(lid, "haiku")) && bestFast == "" {
			bestFast = id
		}
	}

	if wantFlash {
		if bestFlash != "" {
			return bestFlash
		}
		if bestGemini != "" {
			return bestGemini
		}
		if bestFast != "" {
			return bestFast
		}
		return firstID
	}
	if bestGemini != "" {
		return bestGemini
	}
	return firstID
}

func (a *App) doAntigravityUpstreamRequest(r *http.Request, upstreams []string, body []byte, preserveEncoding bool) (*http.Response, string, error) {
	var lastResp *http.Response
	var lastURL string
	var lastErr error

	for idx, base := range upstreams {
		targetURL := base + r.URL.RequestURI()
		var bodyReader io.Reader
		if len(body) > 0 {
			bodyReader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bodyReader)
		if err != nil {
			return nil, "", err
		}
		copyAntigravityForwardHeaders(req.Header, r.Header, preserveEncoding)

		resp, err := a.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		shouldRetry := idx < len(upstreams)-1 && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound || resp.StatusCode >= 500)
		if shouldRetry {
			if lastResp != nil {
				lastResp.Body.Close()
			}
			lastResp = resp
			lastURL = base
			continue
		}
		if lastResp != nil {
			lastResp.Body.Close()
		}
		return resp, base, nil
	}

	if lastResp != nil {
		return lastResp, lastURL, nil
	}
	return nil, "", lastErr
}

type antigravityThinkingLevelSpec struct {
	suffix   string
	display  string
	levelNum int
}

func antigravityCatalogThinkingLevels(model object) []antigravityThinkingLevelSpec {
	supported := antigravitySupportedEfforts(model)
	if len(supported) == 0 {
		return nil
	}
	all := []antigravityThinkingLevelSpec{
		{suffix: "low", display: "Low", levelNum: 1},
		{suffix: "medium", display: "Medium", levelNum: 2},
		{suffix: "high", display: "High", levelNum: 3},
		{suffix: "xhigh", display: "Extra", levelNum: 4},
		{suffix: "max", display: "Max", levelNum: 4},
	}
	var out []antigravityThinkingLevelSpec
	for _, spec := range all {
		if contains(supported, spec.suffix) {
			out = append(out, spec)
		}
	}
	return out
}

func injectAntigravityBYOMCatalog(doc object, models []object) {
	modelsMap := obj(doc["models"])
	if modelsMap == nil {
		modelsMap = object{}
		doc["models"] = modelsMap
	}

	usedSlots := map[string]bool{}
	for _, v := range modelsMap {
		if m := obj(v); m != nil {
			if slot := str(m["model"]); slot != "" {
				usedSlots[slot] = true
			}
		}
	}
	nextSlot := 334
	allocSlot := func() string {
		for nextSlot <= 365 {
			s := fmt.Sprintf("MODEL_PLACEHOLDER_M%d", nextSlot)
			nextSlot++
			if !usedSlots[s] {
				usedSlots[s] = true
				return s
			}
		}
		return ""
	}

	groupedMap := obj(doc["groupedModels"])
	useGrouped := len(groupedMap) > 0

	ordered := antigravityOrderModels(models)
	if len(ordered) > antigravityMaxModels {
		ordered = ordered[:antigravityMaxModels]
	}
	extraBudget := antigravityMaxModels - len(ordered)
	var addedKeys []string

	for _, model := range ordered {
		id := str(model["id"])
		if id == "" {
			continue
		}
		displayName := str(model["name"])
		if displayName == "" {
			displayName = id
		}
		baseKey := "kobashi/" + strings.ToLower(id)

		levels := antigravityCatalogThinkingLevels(model)
		slots := 1
		if len(levels) > 1 && extraBudget > 0 {
			add := min(len(levels)-1, extraBudget)
			slots += add
			extraBudget -= add
		}

		if useGrouped && slots >= 2 {
			selectedSuffixes := antigravitySelectEfforts(antigravitySupportedEfforts(model), slots)
			var groupLevels []any
			var defaultKey string
			var defaultSuffix string
			var otherKeys []string
			for _, lvl := range levels {
				if !contains(selectedSuffixes, lvl.suffix) {
					continue
				}
				slot := allocSlot()
				if slot == "" {
					break
				}
				variantKey := baseKey + "-" + lvl.suffix
				modelsMap[variantKey] = buildAntigravityCatalogEntry(slot, model, fmt.Sprintf("%s (%s)", displayName, lvl.display), lvl.suffix, lvl.levelNum)
				if defaultSuffix == "" {
					defaultSuffix = lvl.suffix
				}
				if lvl.suffix == "medium" || (defaultKey == "" && lvl.suffix == "high") {
					defaultKey = variantKey
					defaultSuffix = lvl.suffix
				} else {
					otherKeys = append(otherKeys, variantKey)
				}
				groupLevels = append(groupLevels, object{
					"thinkingSuffix":      lvl.suffix,
					"thinkingDisplayName": lvl.display,
				})
			}
			if defaultKey != "" {
				addedKeys = append(addedKeys, defaultKey)
			}
			addedKeys = append(addedKeys, otherKeys...)
			if len(groupLevels) > 0 {
				groupedMap[baseKey] = object{
					"displayName":             displayName,
					"defaultThinkingSuffix":   defaultSuffix,
					"supportedThinkingLevels": groupLevels,
				}
			}
			continue
		}

		if slots >= 2 {
			selectedSuffixes := antigravitySelectEfforts(antigravitySupportedEfforts(model), slots)
			for _, lvl := range levels {
				if !contains(selectedSuffixes, lvl.suffix) {
					continue
				}
				slot := allocSlot()
				if slot == "" {
					break
				}
				variantKey := baseKey + "-" + lvl.suffix
				modelsMap[variantKey] = buildAntigravityCatalogEntry(slot, model, fmt.Sprintf("%s (%s)", displayName, lvl.display), lvl.suffix, lvl.levelNum)
				addedKeys = append(addedKeys, variantKey)
			}
			continue
		}

		slot := allocSlot()
		if slot == "" {
			break
		}
		effortSuffix := ""
		levelNum := 0
		if len(levels) > 0 {
			effortSuffix = levels[0].suffix
			levelNum = levels[0].levelNum
		}
		modelsMap[baseKey] = buildAntigravityCatalogEntry(slot, model, displayName, effortSuffix, levelNum)
		addedKeys = append(addedKeys, baseKey)
	}

	if len(addedKeys) == 0 {
		return
	}
	appendAntigravityAgentModelSorts(doc, addedKeys)
}

func buildAntigravityCatalogEntry(slot string, model object, displayName, effortSuffix string, thinkingLevel int) object {
	id := str(model["id"])
	supports := obj(nested(model, "capabilities", "supports"))
	supportsImg := supports["vision"] == true
	supportsThinking := effortSuffix != "" || len(efforts(model)) > 0

	mimeTypes := object{"text/plain": true}
	if supportsImg {
		mimeTypes["image/png"] = true
		mimeTypes["image/jpeg"] = true
		mimeTypes["image/webp"] = true
		mimeTypes["image/gif"] = true
	}

	maxTok := int(number(nested(model, "capabilities", "limits", "max_context_window_tokens")))
	if maxTok <= 0 {
		maxTok = int(number(nested(model, "capabilities", "limits", "max_prompt_tokens")))
	}
	if maxTok <= 0 {
		maxTok = 200000
	}
	maxOut := int(number(nested(model, "capabilities", "limits", "max_output_tokens")))
	if maxOut <= 0 {
		maxOut = 65536
	}
	if maxOut >= maxTok {
		maxOut = maxTok / 2
	}

	modelURL := "gemini-api://" + id
	if effortSuffix != "" {
		modelURL += "@" + effortSuffix
	}

	entry := object{
		"model":                      slot,
		"displayName":                displayName,
		"modelUrl":                   modelURL,
		"maxTokens":                  maxTok,
		"maxOutputTokens":            maxOut,
		"supportsThinking":           supportsThinking,
		"supportsThoughtCirculation": supportsThinking,
		"supportsImages":             supportsImg,
		"supportsVideo":              false,
		"supportsPdf":                false,
		"supportedMimeTypes":         mimeTypes,
		"apiProvider":                "API_PROVIDER_GOOGLE_GEMINI",
		"modelProvider":              "MODEL_PROVIDER_GOOGLE",
		"toolFormatterType":          "TOOL_FORMATTER_TYPE_NONE",
		"quotaInfo": object{
			"remainingFraction": 1.0,
		},
	}
	if supportsThinking && thinkingLevel > 0 {
		entry["thinkingLevel"] = thinkingLevel
	}
	return entry
}

func appendAntigravityAgentModelSorts(doc object, keys []string) {
	toAny := func(in []string) []any {
		out := make([]any, len(in))
		for i, s := range in {
			out[i] = s
		}
		return out
	}

	sorts := arr(doc["agentModelSorts"])
	if len(sorts) == 0 {
		doc["agentModelSorts"] = []any{
			object{
				"displayName": "Recommended",
				"groups": []any{
					object{
						"displayName": "Models",
						"modelIds":    toAny(keys),
					},
				},
			},
		}
		return
	}

	targetIdx := 0
	for i, item := range sorts {
		if m := obj(item); m != nil && strings.EqualFold(str(m["displayName"]), "recommended") {
			targetIdx = i
			break
		}
	}
	sortObj := obj(sorts[targetIdx])
	if sortObj == nil {
		return
	}
	groups := arr(sortObj["groups"])
	if len(groups) == 0 {
		sortObj["groups"] = []any{
			object{
				"displayName": "Models",
				"modelIds":    toAny(keys),
			},
		}
		return
	}
	g0 := obj(groups[0])
	if g0 == nil {
		return
	}
	existing := arr(g0["modelIds"])
	seen := map[string]bool{}
	for _, x := range existing {
		if s := str(x); s != "" {
			seen[s] = true
		}
	}
	for _, k := range keys {
		if !seen[k] {
			existing = append(existing, k)
			seen[k] = true
		}
	}
	g0["modelIds"] = existing
}

func injectAntigravityOrchestratorRolesIntoExperiments(doc object, models []object) {
	flags := arr(doc["flags"])
	doc["flags"] = injectAntigravityOrchestratorRolesFlagList(flags, models)
}

func injectAntigravityOrchestratorRolesIntoAICodeConfig(doc object, models []object) {
	expCfg := obj(doc["experimentConfig"])
	if expCfg == nil {
		expCfg = object{}
		doc["experimentConfig"] = expCfg
	}
	flags := arr(expCfg["experimentFlags"])
	expCfg["experimentFlags"] = injectAntigravityOrchestratorRolesFlagList(flags, models)
}

func injectAntigravityOrchestratorRolesFlagList(flags []any, models []object) []any {
	var keys []string
	seenKey := map[string]bool{}
	for _, model := range antigravityOrderModels(models) {
		id := str(model["id"])
		if id == "" {
			continue
		}
		k := "kobashi/" + strings.ToLower(id)
		if !seenKey[k] {
			seenKey[k] = true
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return flags
	}

	type rolesPayload struct {
		Orchestrators []string `json:"orchestrators"`
		Executors     []string `json:"executors"`
	}

	var targetFlag object
	for _, item := range flags {
		if f := obj(item); f != nil && str(f["name"]) == "orchestrator-model-roles" {
			targetFlag = f
			break
		}
	}

	roles := rolesPayload{}
	if targetFlag != nil {
		if raw := strings.TrimSpace(str(targetFlag["stringValue"])); raw != "" {
			_ = json.Unmarshal([]byte(raw), &roles)
		}
	}
	seenExec := map[string]bool{}
	for _, e := range roles.Executors {
		seenExec[e] = true
	}
	for _, k := range keys {
		if !seenExec[k] {
			seenExec[k] = true
			roles.Executors = append(roles.Executors, k)
		}
	}

	encoded, err := json.Marshal(roles)
	if err != nil {
		return flags
	}
	if targetFlag != nil {
		targetFlag["stringValue"] = string(encoded)
		return flags
	}
	return append(flags, object{
		"name":        "orchestrator-model-roles",
		"stringValue": string(encoded),
	})
}

func copyAntigravityForwardHeaders(dst, src http.Header, preserveEncoding bool) {
	for k, vals := range src {
		lk := strings.ToLower(k)
		if lk == "host" || lk == "connection" || lk == "content-length" || lk == "transfer-encoding" {
			continue
		}
		if !preserveEncoding && lk == "accept-encoding" {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func copyAntigravityResponseHeaders(dst, src http.Header, stripEncoding bool) {
	for k, vals := range src {
		lk := strings.ToLower(k)
		if lk == "connection" || lk == "content-length" || lk == "transfer-encoding" {
			continue
		}
		if stripEncoding && lk == "content-encoding" {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func readAntigravityPossiblyGzipped(resp *http.Response) ([]byte, error) {
	var r io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	}
	const maxBytes = 16 << 20
	b, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxBytes {
		return nil, fmt.Errorf("upstream response exceeded %d bytes", maxBytes)
	}
	return b, nil
}
