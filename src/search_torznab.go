package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Client for the search APIs of Jackett and Prowlarr. The API key goes only to
// the address the user configured. Both programs answer with links to
// themselves that contain the key, so no upstream link is passed on: a result
// carries a rebuilt magnet, an info hash and at most a public details page.

const (
	upstreamBodyLimit = 16 << 20
	upstreamTimeout   = 40 * time.Second
	// Each resolved link makes the indexer manager fetch a page of the indexer.
	resolveLimit    = 10
	resolveParallel = 4
	resolveTimeout  = 10 * time.Second
	magnetTrackers  = 5
)

type indexerClient struct {
	software, base, host, address, key string
	client                             *http.Client
	secret                             *regexp.Regexp
}

func newIndexerClient(target platformTarget) *indexerClient {
	application, _ := target.SourceDescriptor["application"].(map[string]any)
	c := &indexerClient{software: target.Software, address: target.Host, key: strings.TrimSpace(target.Password)}
	transport := &http.Transport{IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10}
	scheme := "http"
	if stringValue(application["scheme"]) == "https" {
		scheme = "https"
		name := stringValue(application["tlsServerName"])
		transport.TLSClientConfig = &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12}
		// A reverse proxy picks the site by name, not by the address we dial.
		if name != "" && target.Port == 443 {
			c.host = name
		} else if name != "" {
			c.host = net.JoinHostPort(name, strconv.Itoa(target.Port))
		}
	}
	c.base = scheme + "://" + net.JoinHostPort(target.Host, strconv.Itoa(target.Port)) + strings.TrimRight(stringValue(application["basePath"]), "/")
	c.client = &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if c.key != "" {
		forms := []string{}
		for _, form := range []string{c.key, url.QueryEscape(c.key), url.PathEscape(c.key)} {
			forms = append(forms, regexp.QuoteMeta(form))
		}
		c.secret = regexp.MustCompile(`(?i)` + strings.Join(forms, "|"))
	}
	return c
}

// open sends one GET. Errors are codes only: the original error names the URL,
// which contains the key for Jackett.
func (c *indexerClient) open(ctx context.Context, path string, query url.Values) (*http.Response, error) {
	if c.software == "prowlarr" {
		// Prowlarr takes the key as a header; Jackett knows the query only.
	} else if strings.HasPrefix(path, "/dl/") {
		query.Set("jackett_apikey", c.key)
	} else {
		query.Set("apikey", c.key)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path+"?"+query.Encode(), nil)
	if err != nil {
		return nil, errors.New("connect_failed")
	}
	req.Host = c.host
	req.Header.Set("Accept", "application/json, application/xml;q=0.9")
	req.Header.Set("User-Agent", "openplayx-connector")
	if c.software == "prowlarr" {
		req.Header.Set("X-Api-Key", c.key)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, transportCode(err)
	}
	return resp, nil
}

func transportCode(err error) error {
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
		return errors.New("timeout")
	}
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var network *net.OpError
	isNetwork := errors.As(err, &network)
	// crypto/tls reports alerts as OpErrors named "remote error"/"local error".
	if errors.As(err, &certificate) || errors.As(err, &record) || strings.Contains(err.Error(), "HTTP response to HTTPS client") ||
		isNetwork && strings.HasSuffix(network.Op, " error") {
		return errors.New("tls_failed")
	}
	if isNetwork {
		return errors.New("connect_failed")
	}
	return errors.New("protocol_error")
}

func (c *indexerClient) get(ctx context.Context, path string, query url.Values) ([]byte, error) {
	resp, err := c.open(ctx, path, query)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, upstreamBodyLimit+1))
	if err != nil {
		return nil, transportCode(err)
	}
	if len(body) > upstreamBodyLimit {
		return nil, errors.New("protocol_error")
	}
	switch code := resp.StatusCode; {
	case code == 200:
		return body, nil
	case code == 401 || code == 403 || code >= 300 && code < 400 && c.loginPage(resp.Header.Get("Location")):
		return nil, errors.New("auth_failed")
	case code == 404 || code >= 300 && code < 400:
		return nil, errors.New("wrong_service")
	case code == 400 && (strings.Contains(string(body), "HTTPS server") || strings.Contains(string(body), "HTTPS port")):
		return nil, errors.New("tls_failed")
	case code == 400 && c.software == "prowlarr" && path == "/api/v1/search":
		return nil, errors.New("indexers_unavailable")
	case code == 429:
		return nil, errors.New("rate_limited")
	case code >= 502 && code <= 504:
		return nil, errors.New("connect_failed")
	}
	return nil, errors.New("protocol_error")
}

// loginPage recognises the software's own login page, so another program that
// redirects to a login is not reported as a wrong key.
func (c *indexerClient) loginPage(location string) bool {
	u, err := url.Parse(location)
	if err != nil {
		return false
	}
	path := strings.ToLower(u.Path)
	jackett := strings.HasSuffix(path, "/ui/login")
	if c.software == "jackett" {
		return jackett
	}
	return strings.HasSuffix(path, "/login") && !jackett
}

// decodeUpstream accepts a value of an unexpected type in single fields;
// those stay empty. The reply as a whole must be JSON of the right shape.
func decodeUpstream(raw []byte, into any) error {
	err := json.Unmarshal(raw, into)
	var mismatch *json.UnmarshalTypeError
	if err == nil || errors.As(err, &mismatch) && mismatch.Field != "" {
		return nil
	}
	return errors.New("wrong_service")
}

// check verifies the software and the key.
func (c *indexerClient) check(ctx context.Context) error {
	if c.software == "jackett" {
		_, err := c.indexers(ctx)
		return err
	}
	raw, err := c.get(ctx, "/api/v1/system/status", url.Values{})
	if err != nil {
		return err
	}
	var status struct{ AppName string }
	if decodeUpstream(raw, &status) != nil || !strings.EqualFold(status.AppName, "prowlarr") {
		return errors.New("wrong_service")
	}
	return nil
}

type indexerInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Enabled  bool   `json:"enabled"`
	Privacy  string `json:"privacy,omitempty"`
	Language string `json:"language,omitempty"`
}

// indexers lists the configured torrent indexers. Prowlarr also returns the
// accounts stored for each of them; only the fields below are read.
func (c *indexerClient) indexers(ctx context.Context) ([]indexerInfo, error) {
	list := []indexerInfo{}
	add := func(id, name string, enabled bool, privacy, language string) {
		list = append(list, indexerInfo{ID: c.text(id, 80), Name: c.text(name, 120), Enabled: enabled, Privacy: c.text(privacy, 20), Language: c.text(language, 20)})
	}
	if c.software == "jackett" {
		raw, err := c.get(ctx, "/api/v2.0/indexers/all/results/torznab/api", url.Values{"t": {"indexers"}, "configured": {"true"}})
		if err != nil {
			return nil, err
		}
		var reply struct {
			XMLName xml.Name
			Code    string `xml:"code,attr"`
			Indexer []struct {
				ID       string `xml:"id,attr"`
				Title    string `xml:"title"`
				Language string `xml:"language"`
				Type     string `xml:"type"`
			} `xml:"indexer"`
		}
		if xml.Unmarshal(raw, &reply) != nil {
			return nil, errors.New("wrong_service")
		}
		switch {
		case reply.XMLName.Local == "error" && reply.Code == "100":
			return nil, errors.New("auth_failed")
		case reply.XMLName.Local == "error":
			return nil, errors.New("protocol_error")
		case reply.XMLName.Local != "indexers":
			return nil, errors.New("wrong_service")
		}
		for _, item := range reply.Indexer {
			add(item.ID, item.Title, true, item.Type, item.Language)
		}
		return list, nil
	}
	raw, err := c.get(ctx, "/api/v1/indexer", url.Values{})
	if err != nil {
		return nil, err
	}
	var reply []struct {
		ID                                int64
		Name, Protocol, Privacy, Language string
		Enable                            bool
	}
	if err := decodeUpstream(raw, &reply); err != nil {
		return nil, err
	}
	for _, item := range reply {
		if item.Protocol == "" || item.Protocol == "torrent" {
			add(strconv.FormatInt(item.ID, 10), item.Name, item.Enable, item.Privacy, item.Language)
		}
	}
	return list, nil
}

type torrentItem struct {
	Title      string  `json:"title"`
	Indexer    string  `json:"indexer"`
	Category   *string `json:"category"`
	SizeBytes  *int64  `json:"size_bytes"`
	Seeders    *int64  `json:"seeders"`
	Leechers   *int64  `json:"leechers"`
	Files      *int64  `json:"files,omitempty"`
	UploadedAt *string `json:"uploaded_at"`
	InfoHash   *string `json:"info_hash"`
	HasMagnet  bool    `json:"has_magnet"`
	Magnet     string  `json:"magnet,omitempty"`
	DetailsURL string  `json:"details_url,omitempty"`

	// link is the software's own download link, for resolve only.
	link      string
	indexerID string
	public    bool
}

type torrentQuery struct {
	Text       string
	Categories []string
}

// search returns all results, unsorted, and the names of indexers that failed.
func (c *indexerClient) search(ctx context.Context, q torrentQuery) ([]torrentItem, []string, error) {
	if c.software == "jackett" {
		return c.searchJackett(ctx, q)
	}
	// -2 selects all torrent indexers (-1 is Usenet).
	query := url.Values{"query": {q.Text}, "type": {"search"}, "indexerIds": {"-2"}, "limit": {"100"}, "offset": {"0"}}
	if len(q.Categories) > 0 {
		query["categories"] = q.Categories
	}
	raw, err := c.get(ctx, "/api/v1/search", query)
	if err != nil {
		return nil, nil, err
	}
	var reply []struct {
		GUID, Title, Indexer, Protocol, PublishDate, InfoURL string
		DownloadURL, MagnetURL, InfoHash                     string
		IndexerID                                            int64
		Size, Files, Seeders, Leechers                       *int64
		Categories                                           []struct{ Name string }
	}
	if err := decodeUpstream(raw, &reply); err != nil {
		return nil, nil, err
	}
	items := []torrentItem{}
	for _, r := range reply {
		if r.Protocol != "" && r.Protocol != "torrent" {
			continue
		}
		names := []string{}
		for _, category := range r.Categories {
			names = append(names, category.Name)
		}
		item := c.item(r.Title, r.Indexer, strings.Join(names, ", "), r.PublishDate, r.InfoURL, r.Size, r.Seeders, r.Leechers, r.Files)
		c.locate(&item, r.InfoHash, r.MagnetURL, r.GUID, r.DownloadURL)
		// A proxied magnet is converted locally by Prowlarr. A download link
		// is fetched from the indexer: only do that where it costs nothing.
		item.indexerID, item.link, item.public = strconv.FormatInt(r.IndexerID, 10), cmp.Or(r.MagnetURL, r.DownloadURL), r.MagnetURL != ""
		items = append(items, item)
	}
	return items, nil, nil
}

func (c *indexerClient) searchJackett(ctx context.Context, q torrentQuery) ([]torrentItem, []string, error) {
	query := url.Values{"Query": {q.Text}}
	if len(q.Categories) > 0 {
		query["Category[]"] = q.Categories
	}
	raw, err := c.get(ctx, "/api/v2.0/indexers/all/results", query)
	if err != nil {
		return nil, nil, err
	}
	var reply struct {
		Results *[]struct {
			GUID, Title, Tracker, TrackerID, TrackerType, CategoryDesc string
			PublishDate, Details, Link, MagnetURI, InfoHash            string
			Size, Files, Seeders, Peers                                *int64
		}
		Indexers []struct {
			ID, Name string
			Status   int
		}
	}
	if decodeUpstream(raw, &reply) != nil || reply.Results == nil {
		return nil, nil, errors.New("wrong_service")
	}
	failed := []string{}
	for _, indexer := range reply.Indexers {
		// 0 unknown, 1 error, 2 OK. The error text is a stack trace: not passed on.
		if name := c.text(cmp.Or(indexer.Name, indexer.ID), 60); indexer.Status != 2 && name != "" && len(failed) < 20 {
			failed = append(failed, name)
		}
	}
	items := []torrentItem{}
	for _, r := range *reply.Results {
		// This API already reports peers without the seeders.
		item := c.item(r.Title, r.Tracker, r.CategoryDesc, r.PublishDate, r.Details, r.Size, r.Seeders, r.Peers, r.Files)
		c.locate(&item, r.InfoHash, r.MagnetURI, r.GUID)
		item.indexerID, item.link, item.public = r.TrackerID, r.Link, r.TrackerType == "public"
		items = append(items, item)
	}
	return items, failed, nil
}

func (c *indexerClient) item(title, indexer, category, published, details string, size, seeders, leechers, files *int64) torrentItem {
	item := torrentItem{Title: c.text(title, 200), Indexer: c.text(indexer, 60), DetailsURL: c.detailsURL(details),
		SizeBytes: positive(size, 1), Seeders: positive(seeders, 0), Leechers: positive(leechers, 0), Files: positive(files, 1)}
	if category = c.text(category, 60); category != "" {
		item.Category = &category
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05"} {
		if at, err := time.Parse(layout, published); err == nil && at.Year() > 1970 {
			text := at.UTC().Format("2006-01-02T15:04:05Z")
			item.UploadedAt = &text
			break
		}
	}
	return item
}

func positive(value *int64, least int64) *int64 {
	if value == nil || *value < least {
		return nil
	}
	return value
}

// locate fills in the info hash and magnet from the first usable candidate.
func (c *indexerClient) locate(item *torrentItem, hash string, links ...string) {
	for _, link := range links {
		if c.useMagnet(item, link) {
			return
		}
	}
	if hash = infoHash(hash); hash != "" {
		item.InfoHash, item.HasMagnet = &hash, true
		item.Magnet = buildMagnet(hash, item.Title, nil)
	}
}

// useMagnet rebuilds a magnet from its checked parts.
func (c *indexerClient) useMagnet(item *torrentItem, link string) bool {
	if len(link) > 16384 || len(link) < 8 || !strings.EqualFold(link[:8], "magnet:?") {
		return false
	}
	query, _ := url.ParseQuery(link[8:])
	hash := ""
	for _, topic := range query["xt"] {
		if len(topic) < 9 || !strings.EqualFold(topic[:9], "urn:btih:") {
			continue
		}
		found := infoHash(topic[9:])
		if found == "" || hash != "" && hash != found {
			return false
		}
		hash = found
	}
	if hash == "" {
		return false
	}
	trackers := []string{}
	for _, tracker := range query["tr"] {
		if len(trackers) < magnetTrackers && c.publicTracker(tracker) && !slices.Contains(trackers, tracker) {
			trackers = append(trackers, tracker)
		}
	}
	item.InfoHash, item.HasMagnet, item.Magnet = &hash, true, buildMagnet(hash, item.Title, trackers)
	return true
}

func buildMagnet(hash, name string, trackers []string) string {
	magnet := "magnet:?xt=urn:btih:" + hash
	if name != "" {
		magnet += "&dn=" + strings.ReplaceAll(url.QueryEscape(shorten(name, 80)), "+", "%20")
	}
	for _, tracker := range trackers {
		magnet += "&tr=" + url.QueryEscape(tracker)
	}
	return magnet
}

// infoHash returns the lowercase hex v1 hash of a hex or base32 one, or "".
func infoHash(value string) string {
	value = strings.TrimSpace(value)
	var raw []byte
	var err error
	switch len(value) {
	case 40:
		raw, err = hex.DecodeString(value)
	case 32:
		raw, err = base32.StdEncoding.DecodeString(strings.ToUpper(value))
	}
	if err != nil || len(raw) != 20 {
		return ""
	}
	return hex.EncodeToString(raw)
}

var (
	credentialName = regexp.MustCompile(`(?i)key|token|pass|auth|secret|session|cookie|^sid$|^pid$|^uk$`)
	// A long random path segment is a personal announce key.
	credentialPath = regexp.MustCompile(`(^|/)[A-Za-z0-9_-]{20,}(/|$)`)
)

// publicURL parses a link that is reachable from anywhere and carries no
// credential.
func (c *indexerClient) publicURL(value string, max int, schemes ...string) *url.URL {
	if len(value) > max || strings.IndexFunc(value, func(r rune) bool { return r <= ' ' || !unicode.IsPrint(r) }) >= 0 || c.secret != nil && c.secret.MatchString(value) {
		return nil
	}
	u, err := url.Parse(value)
	if err != nil || !slices.Contains(schemes, u.Scheme) || u.User != nil || !publicHost(u.Hostname()) || strings.EqualFold(u.Hostname(), c.address) {
		return nil
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil
	}
	for name, values := range query {
		if credentialName.MatchString(name) || c.secret != nil && c.secret.MatchString(name+" "+strings.Join(values, " ")) {
			return nil
		}
	}
	if c.secret != nil && c.secret.MatchString(u.Path) {
		return nil
	}
	return u
}

func (c *indexerClient) detailsURL(value string) string {
	u := c.publicURL(value, 300, "http", "https")
	if u == nil {
		return ""
	}
	u.Fragment, u.RawFragment = "", ""
	return u.String()
}

func (c *indexerClient) publicTracker(value string) bool {
	u := c.publicURL(value, 200, "udp", "http", "https", "ws", "wss")
	return u != nil && !credentialPath.MatchString(u.Path)
}

var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

func publicHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return ip.IsGlobalUnicast() && !ip.IsPrivate() && !sharedAddressSpace.Contains(ip)
	}
	dot := strings.LastIndexByte(host, '.')
	// A last label with a digit first is an address in an unusual notation.
	if dot < 1 || dot == len(host)-1 || host[dot+1] >= '0' && host[dot+1] <= '9' {
		return false
	}
	return !slices.Contains([]string{"local", "localhost", "localdomain", "lan", "home", "internal", "intranet", "private", "corp", "arpa", "test"}, host[dot+1:])
}

func shorten(value string, max int) string {
	if runes := []rune(value); len(runes) > max {
		return strings.TrimSpace(string(runes[:max]))
	}
	return value
}

// text turns untrusted upstream text into one plain line without the key.
func (c *indexerClient) text(value string, max int) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(value, ""))
	value = strings.Join(strings.Fields(value), " ")
	// Before shortening, which could cut the key in half.
	if c.secret != nil {
		value = c.secret.ReplaceAllString(value, "***")
	}
	return shorten(value, max)
}

// resolvable reports whether the software can turn the link into a magnet.
func (t torrentItem) resolvable() bool { return !t.HasMagnet && t.public && t.link != "" }

// markPublic finds Prowlarr results whose only link must be fetched from the
// indexer. That is done for public indexers only: a private one may count it
// as a download.
func (c *indexerClient) markPublic(ctx context.Context, items []torrentItem) {
	needed := func(t torrentItem) bool { return !t.HasMagnet && !t.public && t.link != "" }
	if c.software != "prowlarr" || !slices.ContainsFunc(items, needed) {
		return
	}
	list, err := c.indexers(ctx)
	if err != nil {
		return
	}
	for i := range items {
		if needed(items[i]) {
			items[i].public = slices.ContainsFunc(list, func(info indexerInfo) bool { return info.ID == items[i].indexerID && info.Privacy == "public" })
		}
	}
}

// resolve asks the software for the magnet behind its own links. Results that
// cannot be resolved in time simply stay without a magnet.
func (c *indexerClient) resolve(ctx context.Context, items []torrentItem) {
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	var wait sync.WaitGroup
	slots := make(chan struct{}, resolveParallel)
	left := resolveLimit
	for i := range items {
		if !items[i].resolvable() || left == 0 {
			continue
		}
		left--
		wait.Add(1)
		go func(item *torrentItem) {
			defer wait.Done()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			c.resolveOne(ctx, item)
		}(&items[i])
	}
	wait.Wait()
}

var indexerID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

func (c *indexerClient) resolveOne(ctx context.Context, item *torrentItem) {
	link, err := url.Parse(item.link)
	if err != nil || !indexerID.MatchString(item.indexerID) {
		return
	}
	// Only the opaque parameters are taken over. The request goes to the
	// configured address, whatever host the link names.
	given := link.Query()
	path, name := "/dl/"+item.indexerID+"/", "path"
	if c.software == "prowlarr" {
		path, name = "/api/v1/indexer/"+item.indexerID+"/download", "link"
	}
	if given.Get(name) == "" {
		return
	}
	resp, err := c.open(ctx, path, url.Values{name: {given.Get(name)}, "file": {cmp.Or(given.Get("file"), "t")}})
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		c.useMagnet(item, resp.Header.Get("Location"))
	}
}
