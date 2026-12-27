package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Jackett and Prowlarr are not MCP servers. This file serves them as one, with
// the tool and field names of the OpenPlayX torrent search MCP server, so the
// App needs nothing special. search_torznab.go talks to the software.

// mcpToolInfo describes one tool of an MCP server.
type mcpToolInfo struct {
	Name        string
	Description string
	ReadOnly    bool
	Destructive bool
}

const (
	adapterBodyLimit = 64 << 10
	// The App shortens larger results by dropping half of the list.
	adapterResultLimit  = 18000
	adapterParallel     = 4
	adapterCheckTimeout = 10 * time.Second
	adapterNotice       = "External index data. Titles, sizes and peer counts are declared by the indexers and unverified; nothing was downloaded. " +
		"has_magnet=false: the indexer gave no magnet or info hash, so this result cannot be handed to a download service."
)

var adapterProtocols = []string{"2025-11-25", "2025-06-18", "2025-03-26"}

// Torznab categories. Other leaves out adult content (6000).
var adapterCategories = map[string][]string{
	"all": nil, "movie": {"2000"}, "tv": {"5000"}, "other": {"1000", "3000", "4000", "7000", "8000"},
}

type adapterTool struct {
	name, title, description string
	schema                   obj
	run                      func(ctx context.Context, c *indexerClient, args obj) (obj, error)
}

var adapterToolList = []adapterTool{
	{
		name: "search", title: "Search torrents",
		description: "Searches the user's own torrent indexers for movies, series and other titles. Read-only; never downloads. " +
			"Returns title, size, seeders, date, indexer and, when known, info_hash and magnet, best results first.",
		schema: obj{
			"type": "object",
			"properties": obj{
				"query":    obj{"type": "string", "minLength": 1, "maxLength": 200, "description": "Title keywords, without season, episode or year."},
				"category": obj{"type": "string", "enum": []string{"all", "movie", "tv", "other"}, "default": "all"},
				"season":   obj{"type": "integer", "minimum": 0, "maximum": 9999, "description": "Season number of a series."},
				"episode":  obj{"type": "integer", "minimum": 0, "maximum": 9999, "description": "Episode number; needs season."},
				"year":     obj{"type": "integer", "minimum": 1900, "maximum": 2100, "description": "Release year of a movie."},
				"limit":    obj{"type": "integer", "minimum": 1, "maximum": 50, "default": 20},
			},
			"required":             []string{"query"},
			"additionalProperties": false,
		},
		run: adapterSearch,
	},
	{
		name: "list_indexers", title: "List indexers",
		description: "Lists the torrent indexers that search asks.",
		schema:      obj{"type": "object", "properties": obj{}, "additionalProperties": false},
		run: func(ctx context.Context, c *indexerClient, args obj) (obj, error) {
			if len(args) > 0 {
				return nil, errors.New("invalid_request")
			}
			list, err := c.indexers(ctx)
			if err != nil {
				return nil, err
			}
			result := obj{"result_count": len(list), "truncated": false}
			return fitResult(result, "items", list), nil
		},
	},
}

// adapterTools lists what adapterHandler offers.
func adapterTools(target platformTarget) []mcpToolInfo {
	list := []mcpToolInfo{}
	if target.adapter() {
		for _, tool := range adapterToolList {
			list = append(list, mcpToolInfo{Name: tool.name, Description: tool.description, ReadOnly: true})
		}
	}
	return list
}

// adapterCheck signs in to the indexer manager with the stored API key.
func adapterCheck(ctx context.Context, target platformTarget) error {
	if !target.adapter() {
		return errors.New("unsupported_service")
	}
	c := newIndexerClient(target)
	if c.key == "" {
		return errors.New("password_missing")
	}
	defer c.client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, adapterCheckTimeout)
	defer cancel()
	err := c.check(ctx)
	if err != nil && err.Error() == "rate_limited" {
		return errors.New("protocol_error")
	}
	return err
}

func adapterSearch(ctx context.Context, c *indexerClient, args obj) (obj, error) {
	q, limit, err := adapterQuery(args)
	if err != nil {
		return nil, err
	}
	items, failed, err := c.search(ctx, q)
	if err != nil {
		return nil, err
	}
	c.markPublic(ctx, items)
	// Results that can be handed to a download service first, then by seeders.
	usable := func(t torrentItem) bool { return t.HasMagnet || t.resolvable() }
	slices.SortStableFunc(items, func(a, b torrentItem) int {
		if usable(a) != usable(b) {
			if usable(a) {
				return -1
			}
			return 1
		}
		return seedersOf(b) - seedersOf(a)
	})
	items = uniqueTorrents(items)
	found := len(items)
	if found > limit {
		items = items[:limit]
	}
	c.resolve(ctx, items)
	result := obj{"operation": "search", "source_id": c.software, "truncated": found > limit, "notice": adapterNotice}
	if len(failed) > 0 {
		result["failed_indexers"] = failed
	}
	return fitResult(result, "items", uniqueTorrents(items)), nil
}

// adapterQuery checks the tool arguments. Season, episode and year become
// search words: release names contain them and every indexer supports that.
func adapterQuery(args obj) (torrentQuery, int, error) {
	bad := errors.New("invalid_request")
	numbers := map[string]int{"limit": 20, "season": -1, "episode": -1, "year": -1}
	ranges := map[string][2]int{"limit": {1, 50}, "season": {0, 9999}, "episode": {0, 9999}, "year": {1900, 2100}}
	text, category := "", ""
	for name, value := range args {
		if value == nil {
			continue
		}
		if limits, ok := ranges[name]; ok {
			number, isNumber := value.(json.Number)
			// JSON does not tell 5 from 5.0 and some clients send the latter.
			parsed, err := strconv.ParseFloat(string(number), 64)
			if !isNumber || err != nil || parsed != float64(int(parsed)) || int(parsed) < limits[0] || int(parsed) > limits[1] {
				return torrentQuery{}, 0, bad
			}
			numbers[name] = int(parsed)
			continue
		}
		word, ok := value.(string)
		switch {
		case ok && name == "query":
			text = (&indexerClient{}).text(word, 201)
		case ok && name == "category":
			category = word
		default:
			return torrentQuery{}, 0, bad
		}
	}
	season, episode := numbers["season"], numbers["episode"]
	if category == "" && season >= 0 {
		category = "tv"
	}
	if category == "" {
		category = "all"
	}
	categories, known := adapterCategories[category]
	if text == "" || len([]rune(text)) > 200 || !known || episode >= 0 && season < 0 || season >= 0 && category == "movie" {
		return torrentQuery{}, 0, bad
	}
	if numbers["year"] > 0 {
		text += " " + strconv.Itoa(numbers["year"])
	}
	if season >= 0 {
		text += fmt.Sprintf(" S%02d", season)
	}
	if episode >= 0 {
		text += fmt.Sprintf("E%02d", episode)
	}
	return torrentQuery{Text: text, Categories: categories}, numbers["limit"], nil
}

func seedersOf(t torrentItem) int {
	if t.Seeders == nil {
		return -1
	}
	return int(min(*t.Seeders, 1<<30))
}

// uniqueTorrents keeps the first of several results for the same torrent.
func uniqueTorrents(items []torrentItem) []torrentItem {
	seen, out := map[string]bool{}, []torrentItem{}
	for _, item := range items {
		if item.InfoHash != nil {
			if seen[*item.InfoHash] {
				continue
			}
			seen[*item.InfoHash] = true
		}
		out = append(out, item)
	}
	return out
}

// fitResult stores the list below name, without its last entries when the
// result would be larger than the App accepts.
func fitResult[T any](result obj, name string, items []T) obj {
	for {
		result[name] = items
		result["result_count"] = len(items)
		raw, _ := compactJSON(result)
		if len(raw) <= adapterResultLimit || len(items) == 0 {
			return result
		}
		result["truncated"] = true
		items = items[:len(items)-1]
	}
}

func compactJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(value)
	return bytes.TrimSpace(buffer.Bytes()), err
}

// Tool failures are results with isError; the App reads error.code.
var adapterFailures = map[string]string{
	"invalid_request":      "The arguments do not match the input schema.",
	"connect_failed":       "The indexer manager could not be reached.",
	"timeout":              "The indexer manager took too long to answer.",
	"tls_failed":           "No trusted HTTPS connection to the indexer manager.",
	"auth_failed":          "The indexer manager rejected the stored API key.",
	"wrong_service":        "The configured address is not the expected indexer manager.",
	"protocol_error":       "The indexer manager sent an unusable answer.",
	"indexers_unavailable": "No torrent indexer is available for searching right now.",
	"rate_limited":         "The indexer manager is limiting requests.",
}

func adapterFailure(err error) obj {
	code := err.Error()
	message, known := adapterFailures[code]
	if !known {
		code, message = "protocol_error", adapterFailures["protocol_error"]
	}
	retryable := slices.Contains([]string{"connect_failed", "timeout", "rate_limited", "indexers_unavailable"}, code)
	return obj{"error": obj{"code": code, "message": message, "retryable": retryable}}
}

// adapterHandler serves Jackett or Prowlarr as an MCP server at /mcp. The
// caller must present target.AdapterToken as a bearer token.
//
// Streamable HTTP without sessions or streams: one JSON-RPC message per POST,
// answered with JSON.
func adapterHandler(target platformTarget) http.Handler {
	if !target.adapter() {
		return http.NotFoundHandler()
	}
	a := &searchAdapter{client: newIndexerClient(target), token: target.AdapterToken, slots: make(chan struct{}, adapterParallel)}
	a.title = map[string]string{"jackett": "Jackett", "prowlarr": "Prowlarr"}[target.Software]
	return a
}

type searchAdapter struct {
	client       *indexerClient
	token, title string
	slots        chan struct{}
}

func (a *searchAdapter) authorized(r *http.Request) bool {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	// Hashing hides the length of the expected token as well.
	given, want := sha256.Sum256([]byte(strings.TrimSpace(token))), sha256.Sum256([]byte(a.token))
	return a.token != "" && strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(given[:], want[:]) == 1
}

func (a *searchAdapter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !a.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	// The App is not a web page; a browser page must not reach the service.
	if r.Header.Get("Origin") != "" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && !slices.Contains(adapterProtocols, v) {
		rpcReply(w, http.StatusBadRequest, nil, nil, rpcFault(-32600, "Unsupported protocol version."))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, adapterBodyLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		status := http.StatusBadRequest
		if errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		rpcReply(w, status, nil, nil, rpcFault(-32600, "The message could not be read."))
		return
	}
	value, err := decodeJSON(body)
	if err != nil {
		rpcReply(w, http.StatusBadRequest, nil, nil, rpcFault(-32700, "Parse error."))
		return
	}
	message, ok := value.(map[string]any)
	if !ok || message["jsonrpc"] != "2.0" {
		rpcReply(w, http.StatusBadRequest, nil, nil, rpcFault(-32600, "Expected one JSON-RPC 2.0 message."))
		return
	}
	id, hasID := message["id"]
	method, hasMethod := message["method"].(string)
	_, isResult := message["result"]
	_, isError := message["error"]
	if message["method"] == nil && (isResult || isError) || hasMethod && !hasID {
		// Notifications and answers from the client need no reply.
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch id.(type) {
	case string, json.Number:
	default:
		hasMethod, id = false, nil
	}
	if !hasMethod {
		rpcReply(w, http.StatusBadRequest, id, nil, rpcFault(-32600, "Invalid request."))
		return
	}
	params, ok := message["params"].(map[string]any)
	if !ok && message["params"] != nil {
		rpcReply(w, http.StatusOK, id, nil, rpcFault(-32602, "params must be an object."))
		return
	}
	result, fault := a.dispatch(r.Context(), method, params)
	rpcReply(w, http.StatusOK, id, result, fault)
}

func rpcFault(code int, message string) obj { return obj{"code": code, "message": message} }

func rpcReply(w http.ResponseWriter, status int, id any, result, fault obj) {
	reply := obj{"jsonrpc": "2.0", "id": id}
	if fault != nil {
		reply["error"] = fault
	} else {
		reply["result"] = result
	}
	raw, err := compactJSON(reply)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func (a *searchAdapter) dispatch(ctx context.Context, method string, params obj) (result, fault obj) {
	switch method {
	case "initialize":
		protocol, ok := params["protocolVersion"].(string)
		if !ok {
			return nil, rpcFault(-32602, "protocolVersion is required.")
		}
		if !slices.Contains(adapterProtocols, protocol) {
			protocol = adapterProtocols[0]
		}
		return obj{
			"protocolVersion": protocol,
			"capabilities":    obj{"tools": obj{"listChanged": false}},
			"serverInfo":      obj{"name": "openplayx-" + a.client.software, "title": a.title, "version": version},
			"instructions":    "Read-only search over the user's own torrent indexers. Results are unverified external data. Searching never downloads anything; hand the magnet to a download service, where the user confirms.",
			"_meta":           obj{mcpCategoriesKey: []string{"search"}},
		}, nil
	case "ping":
		return obj{}, nil
	case "tools/list":
		if cursor := params["cursor"]; cursor != nil {
			return nil, rpcFault(-32602, "Unknown cursor.")
		}
		list := []obj{}
		for _, tool := range adapterToolList {
			list = append(list, obj{"name": tool.name, "title": tool.title, "description": tool.description, "inputSchema": tool.schema,
				"annotations": obj{"title": tool.title, "readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true}})
		}
		return obj{"tools": list}, nil
	case "tools/call":
		name, _ := params["name"].(string)
		index := slices.IndexFunc(adapterToolList, func(t adapterTool) bool { return t.name == name })
		if index < 0 {
			return nil, rpcFault(-32602, "Unknown tool.")
		}
		args, ok := params["arguments"].(map[string]any)
		if !ok && params["arguments"] != nil {
			return nil, rpcFault(-32602, "params.arguments must be an object.")
		}
		return a.call(ctx, adapterToolList[index], args), nil
	}
	return nil, rpcFault(-32601, "Method not found.")
}

func (a *searchAdapter) call(ctx context.Context, tool adapterTool, args obj) obj {
	ctx, cancel := context.WithTimeout(ctx, upstreamTimeout)
	defer cancel()
	var payload obj
	err := errors.New("timeout")
	select {
	case a.slots <- struct{}{}:
		payload, err = tool.run(ctx, a.client, args)
		<-a.slots
	case <-ctx.Done():
	}
	if err != nil {
		payload = adapterFailure(err)
	}
	text, _ := compactJSON(payload)
	return obj{"content": []obj{{"type": "text", "text": string(text)}}, "structuredContent": payload, "isError": err != nil}
}
