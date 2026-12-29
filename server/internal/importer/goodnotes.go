package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	_ "image/png"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	pdfpkg "github.com/nananek/nekono-library/server/internal/pdf"
)

type gnEvent struct {
	Kind   int
	Fields []pbField
}

type gnPageEvent struct {
	ID       string
	OrderNum float64
	OrderStr string
	HasNum   bool
	Width    float64
	Height   float64
	BgPage   *int
}

type gnOutlineEvent struct {
	NodeID   string
	ParentID string
	Title    string
	PageID   string
	PageIdx  *int
	SortKey  string
	OrderNum float64
	OrderStr string
	HasOrder bool
	LWW      float64
}

var digitsRe = regexp.MustCompile(`\d+`)

func ParseGoodNotes(ctx context.Context, zipPath string, sink AssetSink) (*ParsedBook, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("%w: open zip: %v", ErrInvalidArchive, err)
	}
	defer zr.Close()
	entries, err := safeZipEntries(zr.File)
	if err != nil {
		return nil, err
	}
	idxFile, ok := entries["index.events.pb"]
	if !ok {
		return nil, fmt.Errorf("%w: goodnotes index.events.pb missing", ErrInvalidBook)
	}
	indexData, err := readZipFile(idxFile, maxZipFileSize)
	if err != nil {
		return nil, err
	}
	events := collectGNEvents(indexData)
	if len(events) == 0 {
		return nil, fmt.Errorf("%w: no goodnotes events found", ErrInvalidBook)
	}

	var title, author string
	pageEvents := map[string]*gnPageEvent{}
	deleted := map[string]bool{}
	bgMap := map[string]gnBGRef{}
	attByID := map[string]gnAttachment{}
	attByName := map[string]string{}
	outlineEvents := []gnOutlineEvent{}

	for _, ev := range events {
		pf := ev.Fields
		switch ev.Kind {
		case 1, 3:
			if s := firstString(pf, 1); s != "" && title == "" {
				title = s
			}
			if a := firstString(pf, 2); a != "" && author == "" {
				author = a
			}
		case 54:
			id := extractID(pf, 1)
			if id == "" {
				continue
			}
			pe := &gnPageEvent{ID: id}
			if f := firstField(pf, 2); f != nil {
				if v, ok := f.asDouble(); ok {
					pe.OrderNum, pe.HasNum = v, true
				} else if s, ok := f.asString(); ok {
					pe.OrderStr = s
				} else if len(f.Bytes) > 0 {
					pe.OrderStr = hex.EncodeToString(f.Bytes)
				}
			}
			if w, ok := firstNum(pf, 3); ok && w > 0 {
				pe.Width = w
			}
			if h, ok := firstNum(pf, 4); ok && h > 0 {
				pe.Height = h
			}
			if pe.Width <= 0 || pe.Height <= 0 {
				nums := plausibleDims(pf)
				if len(nums) >= 2 {
					if pe.Width <= 0 {
						pe.Width = nums[0]
					}
					if pe.Height <= 0 {
						pe.Height = nums[1]
					}
				}
			}
			if p, ok := firstNum(pf, 5); ok && p >= 0 {
				n := int(p)
				pe.BgPage = &n
			}
			pageEvents[id] = pe
		case 55:
			if id := extractID(pf, 1); id != "" {
				deleted[id] = true
			}
		case 2:
			id := extractID(pf, 1)
			if id == "" {
				continue
			}
			ref := gnBGRef{AttachID: extractID(pf, 2)}
			if ref.AttachID == "" {
				ref.AttachID = firstString(pf, 2)
			}
			if p, ok := firstNum(pf, 3); ok && p >= 0 {
				n := int(p)
				ref.Page = &n
			}
			bgMap[id] = ref
		case 6:
			att := gnAttachment{}
			att.ID = extractID(pf, 1)
			if att.ID == "" {
				att.ID = firstString(pf, 1)
			}
			att.Name = firstString(pf, 2)
			if f := firstField(pf, 3); f != nil && len(f.Bytes) > 0 {
				att.Data = f.Bytes
			}
			if att.ID != "" {
				attByID[att.ID] = att
			}
			if att.Name != "" {
				attByName[att.Name] = att.ID
				attByName[path.Base(att.Name)] = att.ID
			}
		case 65:
			oe := parseOutlineEvent(pf, len(outlineEvents))
			outlineEvents = append(outlineEvents, oe)
		}
	}

	// Order pages.
	var pages []*gnPageEvent
	for id, pe := range pageEvents {
		if deleted[id] {
			continue
		}
		pages = append(pages, pe)
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("%w: goodnotes has no pages", ErrInvalidBook)
	}
	sort.SliceStable(pages, func(i, j int) bool {
		a, b := pages[i], pages[j]
		if a.HasNum != b.HasNum {
			return a.HasNum
		}
		if a.HasNum && a.OrderNum != b.OrderNum {
			return a.OrderNum < b.OrderNum
		}
		if a.OrderStr != b.OrderStr {
			return a.OrderStr < b.OrderStr
		}
		return a.ID < b.ID
	})

	// Collect attachments from the zip.
	attPaths := make([]string, 0)
	for name := range entries {
		if strings.HasPrefix(name, "attachments/") {
			attPaths = append(attPaths, name)
		}
	}
	sort.Strings(attPaths)
	var attFiles []attachmentFile
	fileByID := map[string]*attachmentFile{}
	fileByName := map[string]*attachmentFile{}
	fileByBase := map[string]*attachmentFile{}
	for _, name := range attPaths {
		f := entries[name]
		if f.FileInfo().IsDir() {
			continue
		}
		data, err := readZipFile(f, maxZipFileSize)
		if err != nil {
			return nil, err
		}
		af := attachmentFile{name: name, data: data, isPDF: bytes.HasPrefix(data, []byte("%PDF-"))}
		attFiles = append(attFiles, af)
	}
	// Index pointers after slice growth.
	for i := range attFiles {
		af := &attFiles[i]
		fileByName[af.name] = af
		fileByBase[path.Base(af.name)] = af
		base := strings.TrimSuffix(path.Base(af.name), path.Ext(af.name))
		fileByID[base] = af
	}
	for id, a := range attByID {
		if a.Name != "" {
			if af := findAttachment(fileByName, fileByBase, a.Name); af != nil {
				fileByID[id] = af
			}
		}
	}
	var pdfAtts []*attachmentFile
	for i := range attFiles {
		if attFiles[i].isPDF {
			pdfAtts = append(pdfAtts, &attFiles[i])
		}
	}

	pdfCache := map[string]*pdfpkg.Doc{}
	pdfKeys := map[string]string{}
	assetKeys := map[string]string{}
	getPDF := func(af *attachmentFile) (*pdfpkg.Doc, string, error) {
		if d, ok := pdfCache[af.name]; ok {
			return d, pdfKeys[af.name], nil
		}
		d, err := pdfpkg.Parse(af.data)
		if err != nil {
			return nil, "", fmt.Errorf("%w: parse attachment %s: %v", ErrInvalidBook, af.name, err)
		}
		key, err := sink.PutBytes(ctx, af.data, "application/pdf")
		if err != nil {
			return nil, "", err
		}
		pdfCache[af.name] = d
		pdfKeys[af.name] = key
		return d, key, nil
	}

	book := &ParsedBook{
		Title:      title,
		Author:     author,
		SourceKind: "goodnotes",
		Meta:       map[string]any{},
	}
	perPDFCount := map[string]int{}
	for i, pe := range pages {
		ref := bgMap[pe.ID]
		attID := ref.AttachID
		var af *attachmentFile
		if attID != "" {
			if aid, ok := attByName[attID]; ok {
				af = fileByID[aid]
			}
			if af == nil {
				af = fileByID[attID]
			}
			if af == nil {
				af = findAttachment(fileByName, fileByBase, attID)
			}
		}
		if af == nil && len(attFiles) == 1 {
			af = &attFiles[0]
		}
		if af == nil && len(pdfAtts) > 0 {
			chunk := i / 100
			if chunk >= len(pdfAtts) {
				chunk = len(pdfAtts) - 1
			}
			af = pdfAtts[chunk]
		}
		if af == nil && len(attFiles) > 0 {
			af = &attFiles[i%len(attFiles)]
		}
		var page ParsedPage
		page.Idx = i
		page.WidthPt, page.HeightPt = pe.Width, pe.Height
		if af == nil {
			if page.WidthPt <= 0 {
				page.WidthPt = 595
			}
			if page.HeightPt <= 0 {
				page.HeightPt = 842
			}
			book.Pages = append(book.Pages, page)
			continue
		}
		if af.isPDF {
			localRef := ref.Page
			if len(pdfAtts) > 1 && localRef != nil && *localRef >= 100 {
				chunk := *localRef / 100
				if chunk < len(pdfAtts) {
					af = pdfAtts[chunk]
					local := *localRef % 100
					localRef = &local
				}
			}
			doc, key, err := getPDF(af)
			if err != nil {
				// A broken page should be skipped rather than aborting the whole import.
				page.BgRef = map[string]any{"kind": "missing"}
				if page.WidthPt <= 0 {
					page.WidthPt = 595
				}
				if page.HeightPt <= 0 {
					page.HeightPt = 842
				}
				book.Pages = append(book.Pages, page)
				continue
			}
			local := 0
			if localRef != nil {
				local = *localRef
			} else if len(pdfAtts) > 1 {
				local = i % 100
			} else {
				local = perPDFCount[af.name]
			}
			perPDFCount[af.name]++
			if local < 0 || local >= len(doc.Pages) {
				local = local % len(doc.Pages)
				if local < 0 {
					local = 0
				}
			}
			pp := doc.Pages[local]
			if page.WidthPt <= 0 {
				page.WidthPt = pp.WidthPt
			}
			if page.HeightPt <= 0 {
				page.HeightPt = pp.HeightPt
			}
			page.BgRef = map[string]any{"kind": "pdf", "object_key": key, "page": local}
			page.Text = pp.Text
			page.Words = pp.Words
		} else {
			key, wpx, hpx, err := processScanImage(ctx, af.name, af.data, sink)
			if err != nil {
				// Skip unreadable background pages.
				page.BgRef = map[string]any{"kind": "missing"}
				if page.WidthPt <= 0 {
					page.WidthPt = 595
				}
				if page.HeightPt <= 0 {
					page.HeightPt = 842
				}
				book.Pages = append(book.Pages, page)
				continue
			}
			assetKeys[af.name] = key
			if page.WidthPt <= 0 {
				page.WidthPt = float64(wpx) * 72.0 / 150.0
			}
			if page.HeightPt <= 0 {
				page.HeightPt = float64(hpx) * 72.0 / 150.0
			}
			page.BgRef = map[string]any{"kind": "image", "object_key": key}
		}
		book.Pages = append(book.Pages, page)
	}
	if len(book.Pages) > 0 {
		if m, ok := book.Pages[0].BgRef.(map[string]any); ok {
			if k, ok := m["object_key"].(string); ok {
				book.CoverKey = k
			}
		}
	}
	if len(book.Pages) == 0 {
		return nil, fmt.Errorf("%w: goodnotes has no importable pages", ErrInvalidBook)
	}
	book.Outline = buildGNOutline(outlineEvents, pages, len(book.Pages))

	// Handwriting recognition results in search/.
	type textAdd struct {
		idx  int
		text string
	}
	var searchFiles []string
	for name := range entries {
		if strings.HasPrefix(name, "search/") && !strings.HasSuffix(name, "/") {
			searchFiles = append(searchFiles, name)
		}
	}
	sort.Strings(searchFiles)
	var additions []textAdd
	for si, name := range searchFiles {
		data, err := readZipFile(entries[name], maxZipFileSize)
		if err != nil {
			continue
		}
		txt := ""
		if utf8.Valid(data) && isMostlyPrintable(data) {
			txt = strings.TrimSpace(string(data))
		} else {
			parts := extractReadableStrings(data)
			txt = strings.TrimSpace(strings.Join(parts, "\n"))
		}
		if txt == "" {
			continue
		}
		idx := pageFromFileName(name, len(book.Pages))
		if idx < 0 {
			if len(searchFiles) == len(book.Pages) {
				idx = si
			} else {
				idx = 0
			}
		}
		var b strings.Builder
		for _, line := range strings.Split(txt, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			b.WriteString("✍ ")
			b.WriteString(line)
			b.WriteString("\n")
		}
		if b.Len() > 0 {
			additions = append(additions, textAdd{idx: idx, text: strings.TrimRight(b.String(), "\n")})
		}
	}

	// Text boxes and other text in notes/ (RTF strings).
	var noteFiles []string
	for name := range entries {
		if strings.HasPrefix(name, "notes/") && !strings.HasSuffix(name, "/") {
			noteFiles = append(noteFiles, name)
		}
	}
	sort.Strings(noteFiles)
	for ni, name := range noteFiles {
		data, err := readZipFile(entries[name], maxZipFileSize)
		if err != nil {
			continue
		}
		text := extractNotesText(data)
		if strings.TrimSpace(text) == "" {
			continue
		}
		idx := pageFromFileName(name, len(book.Pages))
		if idx < 0 {
			if len(noteFiles) == len(book.Pages) {
				idx = ni
			} else {
				idx = 0
			}
		}
		additions = append(additions, textAdd{idx: idx, text: strings.TrimSpace(text)})
	}
	for _, add := range additions {
		p := &book.Pages[add.idx]
		if p.Text != "" && !strings.HasSuffix(p.Text, "\n") {
			p.Text += "\n"
		}
		p.Text += add.text
	}
	// Search text is normalized by the persistence layer from each page's text.
	return book, nil
}

type gnBGRef struct {
	AttachID string
	Page     *int
}

type attachmentFile struct {
	name  string
	data  []byte
	isPDF bool
}

func findAttachment(byName, byBase map[string]*attachmentFile, want string) *attachmentFile {
	if a := byName[want]; a != nil {
		return a
	}
	if a := byBase[path.Base(want)]; a != nil {
		return a
	}
	wantBase := strings.TrimSuffix(path.Base(want), path.Ext(want))
	if a := byBase[wantBase]; a != nil {
		return a
	}
	return nil
}

type gnAttachment struct {
	ID   string
	Name string
	Data []byte
}

func safeZipEntries(files []*zip.File) (map[string]*zip.File, error) {
	if len(files) > maxZipEntries {
		return nil, fmt.Errorf("%w: too many entries", ErrInvalidArchive)
	}
	entries := make(map[string]*zip.File, len(files))
	var total uint64
	for _, f := range files {
		name := f.Name
		if strings.ContainsRune(name, '\x00') || strings.HasPrefix(name, "/") || path.IsAbs(name) || strings.Contains(name, "\\") {
			return nil, fmt.Errorf("%w: bad path %q", ErrInvalidArchive, name)
		}
		for _, seg := range strings.Split(name, "/") {
			if seg == ".." {
				return nil, fmt.Errorf("%w: path traversal %q", ErrInvalidArchive, name)
			}
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: symlink %q", ErrInvalidArchive, name)
		}
		if f.FileInfo().IsDir() || strings.HasSuffix(name, "/") {
			continue
		}
		if _, dup := entries[name]; dup {
			return nil, fmt.Errorf("%w: duplicate entry %q", ErrInvalidArchive, name)
		}
		if f.UncompressedSize64 > maxZipFileSize {
			return nil, fmt.Errorf("%w: file too large %q", ErrInvalidArchive, name)
		}
		total += f.UncompressedSize64
		if total > maxZipTotalUnpacked {
			return nil, fmt.Errorf("%w: archive too large", ErrInvalidArchive)
		}
		entries[name] = f
	}
	return entries, nil
}

func collectGNEvents(data []byte) []gnEvent {
	return collectGNEventsDepth(data, 0)
}

func collectGNEventsDepth(data []byte, depth int) []gnEvent {
	if depth > 8 || len(data) == 0 {
		return nil
	}
	fs, err := parsePBFields(data)
	if err == nil && len(fs) > 0 {
		if ev, ok := detectGNEvent(fs); ok {
			return []gnEvent{ev}
		}
		var out []gnEvent
		for _, f := range fs {
			if f.Wire == 2 && len(f.Bytes) > 0 {
				out = append(out, collectGNEventsDepth(f.Bytes, depth+1)...)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	// Fallback: length-delimited stream of event messages.
	var out []gnEvent
	rest := data
	for len(rest) > 0 {
		l, n := binaryUvarint(rest)
		if n <= 0 || l <= 0 || l > uint64(len(rest)-n) {
			return out
		}
		frame := rest[n : n+int(l)]
		evs := collectGNEventsDepth(frame, depth+1)
		if len(evs) == 0 {
			return out
		}
		out = append(out, evs...)
		rest = rest[n+int(l):]
	}
	return out
}

func binaryUvarint(b []byte) (uint64, int) {
	var x uint64
	var s uint
	for i, c := range b {
		if i == 10 {
			return 0, -1
		}
		if c < 0x80 {
			return x | uint64(c)<<s, i + 1
		}
		x |= uint64(c&0x7f) << s
		s += 7
	}
	return 0, 0
}

func detectGNEvent(fs []pbField) (gnEvent, bool) {
	tf := firstField(fs, 1)
	if tf == nil || tf.Wire != 0 {
		return gnEvent{}, false
	}
	k := int(tf.Varint)
	switch k {
	case 1, 2, 3, 6, 54, 55, 65:
	default:
		return gnEvent{}, false
	}
	var payload []pbField
	if pf := firstField(fs, 2); pf != nil && pf.Wire == 2 {
		if sub, err := parsePBFields(pf.Bytes); err == nil && len(sub) > 0 {
			payload = sub
		}
	}
	if payload == nil {
		for _, f := range fs {
			if f.Num == 1 && f.Wire == 0 {
				continue
			}
			payload = append(payload, f)
		}
	}
	return gnEvent{Kind: k, Fields: payload}, true
}

func extractID(fs []pbField, num int) string {
	f := firstField(fs, num)
	if f == nil {
		return ""
	}
	if f.Wire == 2 {
		b := f.Bytes
		if len(b) == 16 {
			return hex.EncodeToString(b)
		}
		if isPrintableUTF8(b) {
			s := string(b)
			if len(s) <= 64 && !strings.ContainsAny(s, "/\\") {
				return s
			}
		}
	}
	if f.Wire == 0 {
		return strconv.FormatUint(f.Varint, 10)
	}
	return ""
}

func plausibleDims(fs []pbField) []float64 {
	var out []float64
	for _, f := range fs {
		if f.Wire != 1 && f.Wire != 5 {
			continue
		}
		v, _ := f.asDouble()
		if v >= 10 && v <= 20000 {
			out = append(out, v)
			if len(out) == 2 {
				break
			}
		}
	}
	return out
}

func parseOutlineEvent(pf []pbField, seq int) gnOutlineEvent {
	oe := gnOutlineEvent{}
	oe.Title = firstString(pf, 1)
	oe.NodeID = extractID(pf, 7)
	if oe.NodeID == "" {
		oe.NodeID = extractID(pf, 1)
	}
	if f := firstField(pf, 2); f != nil {
		if f.Wire == 2 {
			if len(f.Bytes) == 16 {
				oe.PageID = hex.EncodeToString(f.Bytes)
			} else if s, ok := f.asString(); ok {
				oe.PageID = s
			}
		} else if v, ok := f.asDouble(); ok {
			n := int(v)
			oe.PageIdx = &n
		}
	}
	oe.ParentID = extractID(pf, 3)
	if f4 := firstField(pf, 4); f4 != nil {
		if s, ok := f4.asString(); ok {
			oe.SortKey = s
		} else if v, ok := f4.asDouble(); ok {
			oe.OrderNum, oe.OrderStr, oe.HasOrder = v, fmt.Sprintf("%020.6f", v), true
		}
	}
	if v, ok := firstNum(pf, 5); ok {
		oe.LWW = v
	}
	if v, ok := firstNum(pf, 6); ok && v > oe.LWW {
		oe.LWW = v
	}
	if oe.NodeID == "" {
		oe.NodeID = fmt.Sprintf("outline-%d-%s", seq, oe.Title)
	}
	return oe
}

func buildGNOutline(events []gnOutlineEvent, orderedPages []*gnPageEvent, pageCount int) []OutlineInput {
	pageIndex := map[string]int{}
	for i, p := range orderedPages {
		pageIndex[p.ID] = i
	}
	// LWW per node ID.
	latest := map[string]gnOutlineEvent{}
	for _, e := range events {
		prev, ok := latest[e.NodeID]
		if !ok || e.LWW >= prev.LWW {
			latest[e.NodeID] = e
		}
	}
	nodes := make([]gnOutlineEvent, 0, len(latest))
	for _, e := range latest {
		nodes = append(nodes, e)
	}
	sort.SliceStable(nodes, func(i, j int) bool {
		if nodes[i].HasOrder && nodes[j].HasOrder && nodes[i].OrderNum != nodes[j].OrderNum {
			return nodes[i].OrderNum < nodes[j].OrderNum
		}
		if nodes[i].SortKey != nodes[j].SortKey {
			return nodes[i].SortKey < nodes[j].SortKey
		}
		return nodes[i].NodeID < nodes[j].NodeID
	})
	children := map[string][]gnOutlineEvent{}
	var roots []gnOutlineEvent
	ids := map[string]bool{}
	for _, n := range nodes {
		ids[n.NodeID] = true
	}
	for _, n := range nodes {
		if n.ParentID != "" && ids[n.ParentID] && n.ParentID != n.NodeID {
			children[n.ParentID] = append(children[n.ParentID], n)
		} else {
			roots = append(roots, n)
		}
	}
	var build func(list []gnOutlineEvent, depth int) []OutlineInput
	build = func(list []gnOutlineEvent, depth int) []OutlineInput {
		if depth > 16 {
			return nil
		}
		out := make([]OutlineInput, 0, len(list))
		for _, n := range list {
			page := 0
			if idx, ok := pageIndex[n.PageID]; ok {
				page = idx
			} else if n.PageIdx != nil {
				page = *n.PageIdx
				if page > 0 && page <= pageCount && !pageIndexHasID(n.PageID) {
					// Heuristic: explicit values larger than 0 are treated as 1-based.
					page--
				}
			}
			if page < 0 {
				page = 0
			}
			if page >= pageCount {
				page = pageCount - 1
			}
			out = append(out, OutlineInput{
				Title:    n.Title,
				PageIdx:  page,
				Children: build(children[n.NodeID], depth+1),
			})
		}
		return out
	}
	return build(roots, 0)
}

func pageIndexHasID(id string) bool { return id != "" }

// pageFromFileName extracts a 1-based page number embedded in a file name.
func pageFromFileName(name string, pageCount int) int {
	base := path.Base(name)
	withoutExt := strings.TrimSuffix(base, path.Ext(base))
	if n, err := strconv.Atoi(withoutExt); err == nil {
		if n >= 1 && n <= pageCount {
			return n - 1
		}
	}
	matches := digitsRe.FindAllString(withoutExt, -1)
	if len(matches) > 0 {
		if n, err := strconv.Atoi(matches[len(matches)-1]); err == nil && n >= 1 && n <= pageCount {
			return n - 1
		}
	}
	return -1
}

func isMostlyPrintable(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	bad := 0
	for _, r := range string(b) {
		if r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		if r < 0x20 || r == 0x7f || r == '\uFFFD' {
			bad++
		}
	}
	return bad*10 < len([]rune(string(b)))
}

func extractNotesText(data []byte) string {
	var parts []string
	if idx := bytes.Index(data, []byte(`{\rtf`)); idx >= 0 {
		for i := idx; i < len(data); i++ {
			if data[i] == '{' && i+4 < len(data) && string(data[i:i+5]) == `{\rtf` {
				block := extractBalancedRTF(data[i:])
				if block != "" {
					if t := rtfToText(block); strings.TrimSpace(t) != "" {
						parts = append(parts, strings.TrimSpace(t))
					}
				}
				i += len(block) - 1
			}
		}
	}
	if len(parts) == 0 {
		for _, s := range extractReadableStrings(data) {
			s = strings.TrimSpace(s)
			if s == "" || strings.Contains(s, "\\rtf") {
				continue
			}
			if len([]rune(s)) >= 2 {
				parts = append(parts, s)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func extractBalancedRTF(b []byte) string {
	depth := 0
	start := -1
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start >= 0 {
					return string(b[start : i+1])
				}
			}
		}
	}
	if start >= 0 {
		return string(b[start:])
	}
	return ""
}

func rtfToText(rtf string) string {
	var b strings.Builder
	depth := 0
	skipDepth := -1
	for i := 0; i < len(rtf); i++ {
		c := rtf[i]
		switch c {
		case '{':
			depth++
			continue
		case '}':
			if skipDepth == depth {
				skipDepth = -1
			}
			depth--
			continue
		case '\\':
			if i+1 >= len(rtf) {
				continue
			}
			next := rtf[i+1]
			switch next {
			case '\\', '{', '}':
				if skipDepth < 0 {
					b.WriteByte(next)
				}
				i++
				continue
			case '\'':
				if i+3 < len(rtf) {
					if v, err := strconv.ParseInt(rtf[i+2:i+4], 16, 16); err == nil {
						if skipDepth < 0 {
							b.WriteByte(byte(v))
						}
					}
					i += 3
				}
				continue
			case 'u':
				j := i + 2
				sign := 1
				if j < len(rtf) && rtf[j] == '-' {
					sign = -1
					j++
				}
				k := j
				for k < len(rtf) && rtf[k] >= '0' && rtf[k] <= '9' {
					k++
				}
				if k > j {
					if n, err := strconv.Atoi(rtf[j:k]); err == nil {
						if skipDepth < 0 {
							b.WriteRune(rune(sign * n))
						}
					}
				}
				// Skip replacement char.
				i = k
				if i < len(rtf) && rtf[i] == '?' {
					i++
				}
				if i < len(rtf) && rtf[i] == ' ' {
					i++
				}
				continue
			}
			j := i + 1
			for j < len(rtf) && ((rtf[j] >= 'a' && rtf[j] <= 'z') || (rtf[j] >= 'A' && rtf[j] <= 'Z')) {
				j++
			}
			word := rtf[i+1 : j]
			switch word {
			case "fonttbl", "colortbl", "stylesheet", "info", "pict", "object", "header", "footer":
				skipDepth = depth
			case "par", "line":
				if skipDepth < 0 {
					b.WriteByte('\n')
				}
			case "tab":
				if skipDepth < 0 {
					b.WriteByte('\t')
				}
			}
			// Consume numeric parameter if present.
			k := j
			if k < len(rtf) && (rtf[k] == '-' || (rtf[k] >= '0' && rtf[k] <= '9')) {
				for k < len(rtf) && ((rtf[k] >= '0' && rtf[k] <= '9') || rtf[k] == '-') {
					k++
				}
			}
			if k < len(rtf) && rtf[k] == ' ' {
				k++
			}
			i = k - 1
			continue
		}
		if c == '\r' || c == '\n' {
			continue
		}
		if skipDepth < 0 {
			b.WriteByte(c)
		}
	}
	txt := strings.TrimSpace(b.String())
	if !utf8.ValidString(txt) {
		return strings.ToValidUTF8(txt, "")
	}
	return txt
}
