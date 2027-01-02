package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	xunicode "golang.org/x/text/encoding/unicode"

	pdfpkg "github.com/nananek/nekono-library/server/internal/pdf"
	"github.com/nananek/nekono-library/server/internal/textsanitize"
)

const (
	gnCoordScale                   = 6.0 / 11.0
	maxGNTextBlobDecodedSize       = 1 << 20
	maxGNTextField32ExpandedTotal  = 8 << 20
	maxGNTextField32Elements       = 4096
	maxGNTextField32Runs           = 1024
	maxGNTextField32RunLength      = 256 << 10
	maxGNTextField32TopFields      = 2048
	maxGNTextField32RunFields      = 32
	maxGNTextField32StyleFields    = 64
	maxGNTextField32FontNameLength = 256
	maxGNTextField32GeometryPt     = 100000.0
	maxGNTextField32FontSizeUnits  = 2000.0
	maxGNTextField32FontSizePt     = maxGNTextField32FontSizeUnits * gnCoordScale
)

type gnPageObj struct {
	PageUUID  string
	BgObjUUID string
	OrigPage  int
	WidthPt   float64
	HeightPt  float64
	HasDims   bool
}

type gnAttachment struct {
	ObjUUID   string
	FileUUID  string
	Size      int64
	StartPage int
	PageCount int
}

type gnEntry struct {
	EntryUUID string
	PageUUID  string
	OrderKey  string
}

type gnOutlineRec struct {
	ItemUUID  string
	EntryUUID string
	Title     string
	Counter   uint64
	Seq       int
}

type gnBuiltPage struct {
	entry     *gnEntry
	pageObj   *gnPageObj
	att       *gnAttachment
	idx       int
	origPage  int
	widthPt   float64
	heightPt  float64
	notesPath string
}

type gnEvent struct {
	Kind     int
	ObjectID string
	Payload  []pbField
}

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
	budget := &zipReadBudget{limit: maxZipTotalUnpacked}
	byLower := make(map[string]*zip.File, len(entries))
	for name, f := range entries {
		byLower[strings.ToLower(name)] = f
	}
	findEntry := func(name string) *zip.File {
		if f, ok := entries[name]; ok {
			return f
		}
		return byLower[strings.ToLower(name)]
	}
	readEntry := func(name string, limit int64) ([]byte, bool, error) {
		f := findEntry(name)
		if f == nil {
			return nil, false, nil
		}
		b, err := readZipFileBudget(f, limit, budget)
		if err != nil {
			return nil, true, err
		}
		return b, true, nil
	}

	idxFile := findEntry("index.events.pb")
	if idxFile == nil {
		return nil, fmt.Errorf("%w: goodnotes index.events.pb missing", ErrInvalidBook)
	}
	idxData, err := readZipFileBudget(idxFile, maxZipFileSize, budget)
	if err != nil {
		return nil, err
	}

	notesManifest := readGNManifest(readEntry, "index.notes.pb")
	searchManifest := readGNManifest(readEntry, "index.search.pb")
	attManifest := readGNManifest(readEntry, "index.attachments.pb")
	_ = searchManifest

	events := parseGNEventStream(idxData)
	book := &ParsedBook{SourceKind: "goodnotes", Meta: map[string]any{}}

	pageObjs := map[string]*gnPageObj{}
	entriesByUUID := map[string]*gnEntry{}
	deletedEntries := map[string]bool{}
	attachments := map[string]*gnAttachment{}
	outlines := map[string]gnOutlineRec{}
	outlineSeq := 0
	var title, origFilename, lang string
	var titleCounter uint64

	for _, ev := range events {
		pf := ev.Payload
		switch ev.Kind {
		case 30:
			if v, _, ok := lwwStringField(pf, 2); ok && v != "" {
				origFilename = v
			}
		case 31:
			if v, c, ok := lwwStringField(pf, 2); ok && v != "" {
				if title == "" || c >= titleCounter {
					title = v
					titleCounter = c
				}
			}
		case 60:
			if v, _, ok := lwwStringField(pf, 2); ok && v != "" {
				lang = v
			} else {
				for _, f := range pf {
					if f.Num == 1 {
						continue
					}
					if s, ok := f.asString(); ok && strings.Contains(s, "_") {
						lang = s
						break
					}
				}
			}
		case 2:
			p := &gnPageObj{}
			p.PageUUID = stringFieldValue(pf, 2)
			p.BgObjUUID = stringFieldValue(pf, 4)
			if f := firstField(pf, 5); f != nil && f.Wire == 0 {
				p.OrigPage = int(f.Varint)
			}
			if f := firstField(pf, 8); f != nil && f.Wire == 2 {
				if sub, err := parsePBFields(f.Bytes); err == nil {
					if w, ok := firstNum(sub, 1); ok && w > 0 {
						p.WidthPt = w * gnCoordScale
					}
					if h, ok := firstNum(sub, 2); ok && h > 0 {
						p.HeightPt = h * gnCoordScale
					}
					p.HasDims = p.WidthPt > 0 && p.HeightPt > 0
				}
			}
			if p.PageUUID != "" {
				if _, ok := pageObjs[p.PageUUID]; !ok {
					pageObjs[p.PageUUID] = p
				}
			}
		case 6:
			a := &gnAttachment{}
			a.ObjUUID = stringFieldValue(pf, 1)
			a.FileUUID = stringFieldValue(pf, 2)
			if f := firstField(pf, 5); f != nil && f.Wire == 0 {
				a.Size = int64(f.Varint)
			}
			if f := firstField(pf, 12); f != nil && f.Wire == 2 {
				if sub, err := parsePBFields(f.Bytes); err == nil {
					if f1 := firstField(sub, 1); f1 != nil && f1.Wire == 0 {
						a.StartPage = int(f1.Varint)
					}
					if f2 := firstField(sub, 2); f2 != nil && f2.Wire == 0 {
						a.PageCount = int(f2.Varint)
					}
				}
			}
			if a.StartPage <= 0 {
				a.StartPage = 1
			}
			if a.ObjUUID != "" {
				attachments[a.ObjUUID] = a
			}
		case 54:
			entryUUID := stringFieldValue(pf, 2)
			if entryUUID == "" {
				continue
			}
			pageUUID, _, _ := lwwStringField(pf, 3)
			orderKey, _, _ := lwwStringField(pf, 4)
			entriesByUUID[entryUUID] = &gnEntry{EntryUUID: entryUUID, PageUUID: pageUUID, OrderKey: orderKey}
		case 55:
			if f := firstField(pf, 2); f != nil {
				if s, ok := f.asString(); ok && s != "" {
					deletedEntries[s] = true
				}
			}
		case 65:
			itemUUID := stringFieldValue(pf, 2)
			if itemUUID == "" {
				continue
			}
			target := stringFieldValue(pf, 1)
			if target == "" {
				target = ev.ObjectID
			}
			titleVal, counter, _ := lwwStringField(pf, 5)
			outlineSeq++
			rec := gnOutlineRec{ItemUUID: itemUUID, EntryUUID: target, Title: titleVal, Counter: counter, Seq: outlineSeq}
			if prev, ok := outlines[itemUUID]; !ok || counter >= prev.Counter {
				outlines[itemUUID] = rec
			}
		}
	}

	if title == "" && origFilename != "" {
		base := path.Base(origFilename)
		title = strings.TrimSuffix(base, path.Ext(base))
	}

	// Order page entries by fractional order key, removing deleted entries.
	var ordered []*gnEntry
	for id, e := range entriesByUUID {
		if deletedEntries[id] {
			continue
		}
		ordered = append(ordered, e)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].OrderKey != ordered[j].OrderKey {
			return ordered[i].OrderKey < ordered[j].OrderKey
		}
		return ordered[i].EntryUUID < ordered[j].EntryUUID
	})
	if len(ordered) == 0 {
		return nil, fmt.Errorf("%w: goodnotes has no pages", ErrInvalidBook)
	}

	// Resolve attachment paths.
	attachmentPath := func(fileUUID string) string {
		if p := attManifest[strings.ToLower(fileUUID)]; p != "" {
			return p
		}
		return "attachments/" + fileUUID
	}
	deriveName := deriveUUIDFilename
	notesPathForEntry := func(entryUUID string) string {
		if p := notesManifest[strings.ToLower(entryUUID)]; p != "" {
			return p
		}
		return "notes/" + deriveName(entryUUID)
	}

	type cachedAttachment struct {
		data  []byte
		found bool
		err   error
	}
	attachmentBytesCache := map[string]cachedAttachment{}
	attachmentBytes := func(fpath string) ([]byte, bool, error) {
		if c, ok := attachmentBytesCache[fpath]; ok {
			return c.data, c.found, c.err
		}
		data, found, err := readEntry(fpath, maxZipFileSize)
		attachmentBytesCache[fpath] = cachedAttachment{data: data, found: found, err: err}
		return data, found, err
	}
	type cachedImageResult struct {
		key string
		w   int
		h   int
		err error
	}
	imageCache := map[string]cachedImageResult{}
	processAttachedImage := func(fpath string) (string, int, int, error) {
		if c, ok := imageCache[fpath]; ok {
			return c.key, c.w, c.h, c.err
		}
		data, found, err := attachmentBytes(fpath)
		if err == nil && !found {
			err = fmt.Errorf("attachment %s missing", fpath)
		}
		var key string
		var w, h int
		if err == nil {
			key, w, h, err = processScanImage(ctx, fpath, data, sink)
		}
		imageCache[fpath] = cachedImageResult{key: key, w: w, h: h, err: err}
		return key, w, h, err
	}

	type cachedPDF struct {
		doc    *pdfpkg.Doc
		raster *pdfpkg.Rasterizer
	}
	pdfCache := map[string]*cachedPDF{}
	defer func() {
		for _, c := range pdfCache {
			if c != nil && c.raster != nil {
				c.raster.Close()
			}
		}
	}()
	processPDF := func(att *gnAttachment) (*cachedPDF, error) {
		fpath := attachmentPath(att.FileUUID)
		if c, ok := pdfCache[fpath]; ok {
			return c, nil
		}
		data, found, err := attachmentBytes(fpath)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("attachment %s missing", fpath)
		}
		d, err := pdfpkg.Parse(data)
		if err != nil {
			return nil, err
		}
		raster, err := pdfpkg.NewRasterizer(ctx, data)
		if err != nil {
			return nil, err
		}
		c := &cachedPDF{doc: d, raster: raster}
		pdfCache[fpath] = c
		return c, nil
	}

	var built []*gnBuiltPage
	pageByEntry := map[string]int{}
	pageByPageUUID := map[string]int{}

	for _, e := range ordered {
		po := pageObjs[e.PageUUID]
		if po == nil {
			book.Warnings = append(book.Warnings, fmt.Sprintf("page entry %s references missing page object %s", e.EntryUUID, e.PageUUID))
			continue
		}
		att := attachments[po.BgObjUUID]
		if att == nil {
			book.Warnings = append(book.Warnings, fmt.Sprintf("page entry %s references missing attachment %s", e.EntryUUID, po.BgObjUUID))
			continue
		}
		fpath := attachmentPath(att.FileUUID)
		data, found, err := attachmentBytes(fpath)
		if err != nil || !found {
			book.Warnings = append(book.Warnings, fmt.Sprintf("page entry %s missing attachment file %s", e.EntryUUID, fpath))
			continue
		}
		idx := len(book.Pages)
		pp := ParsedPage{Idx: idx}
		builtPage := &gnBuiltPage{entry: e, pageObj: po, att: att, idx: idx, origPage: po.OrigPage, notesPath: notesPathForEntry(e.EntryUUID)}
		if bytes.HasPrefix(data, []byte("%PDF-")) {
			pdfRes, err := processPDF(att)
			if err != nil {
				book.Warnings = append(book.Warnings, fmt.Sprintf("page %d (%s): %v", idx+1, fpath, err))
				continue
			}
			doc := pdfRes.doc
			local := po.OrigPage - 1
			if local < 0 {
				local = 0
			}
			if local >= len(doc.Pages) {
				local = po.OrigPage - att.StartPage
			}
			if local < 0 || local >= len(doc.Pages) {
				book.Warnings = append(book.Warnings, fmt.Sprintf("page %d: original PDF page %d out of range (pdf pages=%d, start=%d)", idx+1, po.OrigPage, len(doc.Pages), att.StartPage))
				continue
			}
			img, err := pdfRes.raster.RenderPage(ctx, local)
			if err != nil {
				book.Warnings = append(book.Warnings, fmt.Sprintf("page %d (%s): render pdf page: %v", idx+1, fpath, err))
				continue
			}
			key, err := sink.PutBytes(ctx, img.Data, img.ContentType)
			if err != nil {
				book.Warnings = append(book.Warnings, fmt.Sprintf("page %d (%s): store image: %v", idx+1, fpath, err))
				continue
			}
			pdfPage := doc.Pages[local]
			pp.WidthPt, pp.HeightPt = img.WidthPt, img.HeightPt
			if po.HasDims {
				pp.WidthPt, pp.HeightPt = po.WidthPt, po.HeightPt
			}
			pp.BgRef = imageBackgroundRef(key, img)
			pp.Text = pdfPage.Text
			pp.Words = pdfPage.Words
			builtPage.widthPt, builtPage.heightPt = pp.WidthPt, pp.HeightPt
		} else {
			key, wpx, hpx, err := processAttachedImage(fpath)
			if err != nil {
				book.Warnings = append(book.Warnings, fmt.Sprintf("page %d (%s): %v", idx+1, fpath, err))
				continue
			}
			if po.HasDims {
				pp.WidthPt, pp.HeightPt = po.WidthPt, po.HeightPt
			} else {
				pp.WidthPt = float64(wpx) * 72.0 / 150.0
				pp.HeightPt = float64(hpx) * 72.0 / 150.0
			}
			pp.BgRef = map[string]any{"kind": "image", "object_key": key, "width_px": wpx, "height_px": hpx}
			builtPage.widthPt, builtPage.heightPt = pp.WidthPt, pp.HeightPt
		}
		book.Pages = append(book.Pages, pp)
		built = append(built, builtPage)
		pageByEntry[strings.ToLower(e.EntryUUID)] = idx
		if po.PageUUID != "" {
			pageByPageUUID[strings.ToLower(po.PageUUID)] = idx
		}
	}
	if len(book.Pages) == 0 {
		return nil, fmt.Errorf("%w: goodnotes has no importable pages", ErrInvalidBook)
	}
	if m, ok := book.Pages[0].BgRef.(map[string]any); ok {
		if k, ok := m["object_key"].(string); ok {
			book.CoverKey = k
		}
	}
	book.Title = title
	book.Lang = lang

	// Parse notes/<entryUUID last byte +1> for annotation elements.
	var extraText = make(map[int][]string)
	field32Budget := newGNTextField32Budget()
	for _, bp := range built {
		data, found, err := readEntry(bp.notesPath, maxZipFileSize)
		if err != nil {
			book.Warnings = append(book.Warnings, fmt.Sprintf("page %d notes: %v", bp.idx+1, err))
			continue
		}
		if !found || len(data) == 0 {
			continue
		}
		elems, texts, warnings := parseGNNotesWithBudget(data, bp.idx, func(attachmentUUID string) (string, bool) {
			imgPath := attachmentPath(attachmentUUID)
			key, _, _, err := processAttachedImage(imgPath)
			if err != nil {
				return "", false
			}
			return strings.TrimPrefix(key, "assets/"), true
		}, field32Budget)
		book.Warnings = append(book.Warnings, warnings...)
		if len(elems) > 0 {
			book.Elements = append(book.Elements, elems...)
		}
		if len(texts) > 0 {
			extraText[bp.idx] = append(extraText[bp.idx], texts...)
		}
	}
	for idx, texts := range extraText {
		for _, t := range texts {
			if t == "" {
				continue
			}
			if book.Pages[idx].Text != "" && !strings.HasSuffix(book.Pages[idx].Text, "\n") {
				book.Pages[idx].Text += "\n"
			}
			book.Pages[idx].Text += t
		}
	}

	// Parse search/ files: PDF extracted text and handwriting recognition.
	var searchPaths []string
	for name := range entries {
		if strings.HasPrefix(name, "search/") && !strings.HasSuffix(name, "/") {
			searchPaths = append(searchPaths, name)
		}
	}
	sort.Strings(searchPaths)
	derivedPageNames := map[string]int{}
	for _, bp := range built {
		derivedPageNames[strings.ToLower(deriveName(bp.entry.EntryUUID))] = bp.idx
		if bp.pageObj != nil && bp.pageObj.PageUUID != "" {
			derivedPageNames[strings.ToLower(deriveName(bp.pageObj.PageUUID))] = bp.idx
		}
	}
	// Attachment object UUID -> pages referencing it with original PDF page numbers.
	attObjByLower := map[string]*gnAttachment{}
	for _, a := range attachments {
		attObjByLower[strings.ToLower(a.ObjUUID)] = a
	}
	var handwritingFiles []struct {
		path string
		text string
	}
	searchOrdinal := 0
	for _, sp := range searchPaths {
		base := strings.ToLower(path.Base(sp))
		data, _, err := readEntry(sp, maxZipFileSize)
		if err != nil {
			book.Warnings = append(book.Warnings, fmt.Sprintf("search %s: %v", sp, err))
			continue
		}
		if att, ok := attObjByLower[base]; ok {
			// PDF extracted text: varint-delimited records.
			recs := parseDelimitedFields(data)
			for _, rec := range recs {
				text, ok := stringAt(rec, 1)
				if !ok {
					continue
				}
				pageNum := 0
				if f := firstField(rec, 2); f != nil && f.Wire == 0 {
					pageNum = int(f.Varint)
				}
				for _, bp := range built {
					if bp.att == att && bp.origPage == pageNum {
						if strings.TrimSpace(book.Pages[bp.idx].Text) == "" {
							book.Pages[bp.idx].Text = text
						}
					}
				}
			}
			continue
		}
		fs, err := parsePBFields(data)
		if err != nil || len(fs) == 0 {
			continue
		}
		// Handwriting recognition single message {5: UUID, 6: repeated blocks}.
		uuidVal := stringFieldValue(fs, 5)
		var parts []string
		for _, blk := range fieldByNum(fs, 6) {
			if blk.Wire != 2 {
				continue
			}
			bfs, err := parsePBFields(blk.Bytes)
			if err != nil {
				continue
			}
			for _, candField := range fieldByNum(bfs, 3) {
				if s, ok := candField.asString(); ok && s != "" {
					parts = append(parts, s)
					break
				}
			}
		}
		text := strings.Join(parts, " ")
		if strings.TrimSpace(text) == "" {
			continue
		}
		idx := -1
		if u := strings.ToLower(uuidVal); u != "" {
			if i, ok := pageByEntry[u]; ok {
				idx = i
			} else if i, ok := pageByPageUUID[u]; ok {
				idx = i
			} else if i, ok := derivedPageNames[u]; ok {
				idx = i
			}
		}
		if idx < 0 {
			if i, ok := derivedPageNames[base]; ok {
				idx = i
			}
		}
		if idx < 0 {
			// If field 5 is the source UUID (before +1), map it as well.
			if src := inverseDeriveUUID(base); src != "" {
				if i, ok := pageByEntry[src]; ok {
					idx = i
				} else if i, ok := pageByPageUUID[src]; ok {
					idx = i
				}
			}
		}
		handwritingFiles = append(handwritingFiles, struct {
			path string
			text string
		}{path: sp, text: text})
		searchOrdinal++
		if idx >= 0 {
			appendHandwriting(&book.Pages[idx], text)
			handwritingFiles[len(handwritingFiles)-1].text = ""
		}
	}
	// Sequential fallback for page search files whose UUID cannot be mapped yet.
	var unmatched []int
	for i, h := range handwritingFiles {
		if h.text != "" {
			unmatched = append(unmatched, i)
		}
	}
	if len(unmatched) == len(book.Pages) {
		for i, hi := range unmatched {
			appendHandwriting(&book.Pages[i], handwritingFiles[hi].text)
		}
	} else if len(unmatched) > 0 {
		// Best effort: attach unmatched files to the first page and record a warning.
		for _, hi := range unmatched {
			appendHandwriting(&book.Pages[0], handwritingFiles[hi].text)
		}
		book.Warnings = append(book.Warnings, fmt.Sprintf("%d handwriting search files could not be mapped by UUID", len(unmatched)))
	}

	// Build outline tree (flat, sorted by target page order).
	var outRecs []gnOutlineRec
	for _, r := range outlines {
		outRecs = append(outRecs, r)
	}
	sort.SliceStable(outRecs, func(i, j int) bool {
		pi, pj := pageByEntry[strings.ToLower(outRecs[i].EntryUUID)], pageByEntry[strings.ToLower(outRecs[j].EntryUUID)]
		if pi != pj {
			return pi < pj
		}
		if outRecs[i].Seq != outRecs[j].Seq {
			return outRecs[i].Seq < outRecs[j].Seq
		}
		return outRecs[i].ItemUUID < outRecs[j].ItemUUID
	})
	for _, r := range outRecs {
		idx, ok := pageByEntry[strings.ToLower(r.EntryUUID)]
		if !ok {
			// Orphan bookmark referencing a deleted/unknown page.
			continue
		}
		if strings.TrimSpace(r.Title) == "" {
			continue
		}
		book.Outline = append(book.Outline, OutlineInput{Title: r.Title, PageIdx: idx})
	}
	return sanitizeParsedBook(book), nil
}

func appendHandwriting(p *ParsedPage, text string) {
	if p.Text != "" && !strings.HasSuffix(p.Text, "\n") {
		p.Text += "\n"
	}
	p.Text += "✍ " + text
}

func readGNManifest(readEntry func(string, int64) ([]byte, bool, error), name string) map[string]string {
	out := map[string]string{}
	data, ok, err := readEntry(name, maxZipFileSize)
	if err != nil || !ok || len(data) == 0 {
		return out
	}
	for _, rec := range parseDelimitedFields(data) {
		id, ok1 := stringAt(rec, 1)
		p, ok2 := stringAt(rec, 2)
		if ok1 && ok2 && id != "" && p != "" {
			out[strings.ToLower(id)] = p
		}
	}
	return out
}

func parseDelimitedFields(data []byte) [][]pbField {
	var out [][]pbField
	rest := data
	for len(rest) > 0 {
		l, n := binary.Uvarint(rest)
		if n <= 0 || l == 0 || l > uint64(len(rest)-n) {
			break
		}
		rec := rest[n : n+int(l)]
		rest = rest[n+int(l):]
		fs, err := parsePBFields(rec)
		if err != nil {
			continue
		}
		out = append(out, fs)
	}
	return out
}

func parseGNEventStream(data []byte) []gnEvent {
	recs := parseDelimitedFields(data)
	var out []gnEvent
	for _, fs := range recs {
		objID := stringFieldValue(fs, 1)
		var payload []pbField
		kind := 0
		for _, f := range fs {
			if f.Num == 1 || f.Wire != 2 {
				continue
			}
			sub, err := parsePBFields(f.Bytes)
			if err != nil {
				continue
			}
			if kind == 0 || f.Num > kind {
				kind = f.Num
				payload = sub
			}
		}
		if kind == 0 {
			continue
		}
		out = append(out, gnEvent{Kind: kind, ObjectID: objID, Payload: payload})
	}
	return out
}

func stringFieldValue(fs []pbField, num int) string {
	f := firstField(fs, num)
	if f == nil {
		return ""
	}
	if s, ok := f.asString(); ok {
		return s
	}
	return ""
}

func stringAt(fs []pbField, num int) (string, bool) {
	return firstString(fs, num), firstString(fs, num) != ""
}

// lwwStringField unwraps {1: value, 2: {1: counter, 2: hash}} and also accepts
// a direct string value for robustness.
func lwwStringField(fs []pbField, num int) (string, uint64, bool) {
	f := firstField(fs, num)
	if f == nil || f.Wire != 2 {
		return "", 0, false
	}
	sub, err := parsePBFields(f.Bytes)
	if err == nil && len(sub) > 0 {
		vf := firstField(sub, 1)
		if vf != nil {
			val := ""
			if s, ok := vf.asString(); ok {
				val = s
			} else if len(vf.Bytes) > 0 && utf8.Valid(vf.Bytes) {
				s := textsanitize.String(string(vf.Bytes))
				if isPrintableUTF8([]byte(s)) {
					val = s
				}
			}
			if val != "" {
				var counter uint64
				if ver := firstField(sub, 2); ver != nil && ver.Wire == 2 {
					if vfs, err := parsePBFields(ver.Bytes); err == nil {
						if cf := firstField(vfs, 1); cf != nil && cf.Wire == 0 {
							counter = cf.Varint
						}
					}
				}
				return val, counter, true
			}
		}
	}
	if s, ok := f.asString(); ok {
		return s, 0, true
	}
	return "", 0, false
}

func deriveUUIDFilename(id string) string {
	id = strings.TrimSpace(id)
	if len(id) < 2 {
		return id
	}
	suffix := id[len(id)-2:]
	v, err := strconv.ParseUint(suffix, 16, 8)
	if err != nil {
		return id
	}
	nv := (v + 1) & 0xff
	upper := strings.ToUpper(suffix) == suffix && strings.ContainsAny(suffix, "ABCDEF")
	format := "%02x"
	if upper {
		format = "%02X"
	}
	return id[:len(id)-2] + fmt.Sprintf(format, nv)
}

func inverseDeriveUUID(name string) string {
	name = strings.TrimSpace(name)
	if len(name) < 2 {
		return ""
	}
	suffix := name[len(name)-2:]
	v, err := strconv.ParseUint(suffix, 16, 8)
	if err != nil {
		return ""
	}
	nv := (v + 0xff) & 0xff
	upper := strings.ToUpper(suffix) == suffix && strings.ContainsAny(suffix, "ABCDEF")
	format := "%02x"
	if upper {
		format = "%02X"
	}
	return strings.ToLower(name[:len(name)-2] + fmt.Sprintf(format, nv))
}

func parseGNNotes(data []byte, pageIdx int, resolveAttachment func(string) (string, bool)) ([]ParsedElement, []string) {
	elems, texts, _ := parseGNNotesWithBudget(data, pageIdx, resolveAttachment, newGNTextField32Budget())
	return elems, texts
}

func parseGNNotesWithBudget(data []byte, pageIdx int, resolveAttachment func(string) (string, bool), budget *gnTextField32Budget) ([]ParsedElement, []string, []string) {
	records := parseDelimitedFields(data)
	var elems []ParsedElement
	var texts []string
	var warnings []string
	limitWarnings := 0
	for i := 0; i+1 < len(records); i += 2 {
		ver := records[i]
		payload := records[i+1]
		elemID, ok1 := stringAt(ver, 1)
		if !ok1 || uuid.Validate(elemID) != nil {
			// Try shifting by one if the pair is not aligned.
			if _, _, ok := firstElementField(records[i]); ok || i+2 >= len(records) {
				continue
			}
			i--
			continue
		}
		var counter uint64
		var lwwHash string
		if vf := firstField(ver, 2); vf != nil && vf.Wire == 2 {
			if vfs, err := parsePBFields(vf.Bytes); err == nil {
				if cf := firstField(vfs, 1); cf != nil && cf.Wire == 0 {
					counter = cf.Varint
				}
				if hf := firstField(vfs, 2); hf != nil && hf.Wire == 0 {
					lwwHash = strconv.FormatUint(hf.Varint, 10)
				}
			}
		}
		top, kind, ok := firstElementField(payload)
		if !ok {
			continue
		}
		if kind == 21 {
			wrapperID, posBytes, sizeBytes, f32Bytes, f32Present, ok := scanGNWrapper21(top.Bytes)
			if !ok {
				continue
			}
			if wrapperID != "" {
				elemID = wrapperID
			}
			if uuid.Validate(elemID) != nil {
				continue
			}
			result, status := parseGNTextField32Core(elemID, posBytes, sizeBytes, f32Bytes, f32Present, budget)
			if status == gnTextField32Limit {
				if limitWarnings < 4 {
					warnings = append(warnings, fmt.Sprintf("page %d: field 32 text element skipped: archive limit exceeded", pageIdx+1))
					limitWarnings++
				}
				continue
			}
			if status != gnTextField32OK {
				continue
			}
			if result.markerLimit && limitWarnings < 4 {
				warnings = append(warnings, fmt.Sprintf("page %d: field 32 markers truncated: archive limit exceeded", pageIdx+1))
				limitWarnings++
			}
			// Marker formatting is stored behind the text element so text is
			// drawn on top of its highlight band.
			for _, markerData := range result.markers {
				markerID, _ := markerData["id"].(string)
				elems = append(elems, ParsedElement{
					PageIdx: pageIdx, ElemID: markerID, Kind: "stroke",
					Data:       markerData,
					LWWCounter: counter, LWWHash: lwwHash,
				})
			}
			elems = append(elems, ParsedElement{
				PageIdx: pageIdx, ElemID: elemID, Kind: "text",
				Data:       result.textData,
				LWWCounter: counter, LWWHash: lwwHash,
			})
			if result.text != "" {
				texts = append(texts, result.text)
			}
			continue
		}
		sub, err := parsePBFields(top.Bytes)
		if err != nil {
			continue
		}
		payloadElemID := stringFieldValue(sub, 1)
		if payloadElemID != "" {
			elemID = payloadElemID
		}
		if uuid.Validate(elemID) != nil {
			continue
		}
		switch kind {
		case 7: // stroke
			color := colorFromFields(sub, 4)
			blob := []byte(nil)
			if bf := firstField(sub, 2); bf != nil && bf.Wire == 2 {
				blob = bf.Bytes
			}
			gnPts, penWidth := parseBV41(blob)
			if len(gnPts) < 2 {
				continue
			}
			pts := make([][]float64, 0, len(gnPts))
			for _, pt := range gnPts {
				pts = append(pts, []float64{pt[0] * gnCoordScale, pt[1] * gnCoordScale, 1.0})
			}
			tool := "pen"
			if color[3] < 0.999 {
				tool = "marker"
			}
			width := penWidth * gnCoordScale
			if width <= 0 {
				width = 2.0
			}
			elems = append(elems, ParsedElement{
				PageIdx: pageIdx, ElemID: elemID, Kind: "stroke",
				Data: map[string]any{
					"id": elemID, "type": "stroke", "tool": tool,
					"color": []float64{color[0], color[1], color[2], color[3]},
					"width": width, "points": pts,
				},
				LWWCounter: counter, LWWHash: lwwHash,
			})
		case 1: // image
			frame, ok := parseGNFrame(sub)
			if !ok {
				continue
			}
			attUUID := stringFieldValue(sub, 4)
			if attUUID == "" {
				attUUID = stringFieldValue(ver, 4)
			}
			if attUUID == "" {
				continue
			}
			sha, ok := resolveAttachment(attUUID)
			if !ok {
				continue
			}
			elems = append(elems, ParsedElement{
				PageIdx: pageIdx, ElemID: elemID, Kind: "image",
				Data: map[string]any{
					"id": elemID, "type": "image", "attachment": sha, "frame": frame,
				},
				LWWCounter: counter, LWWHash: lwwHash,
			})
		case 8: // text box
			frame, ok := parseGNTextFrame(sub)
			if !ok {
				continue
			}
			rtf := stringFieldValue(sub, 6)
			if rtf == "" {
				if f := firstField(sub, 6); f != nil && f.Wire == 2 {
					rtf = string(f.Bytes)
				}
			}
			decodedText, rtfStyle := decodeRTFText(rtf)
			text := strings.TrimSpace(decodedText)
			fontSize := 12.0 * gnCoordScale
			if rtfStyle.HasFontSize && rtfStyle.FontSizeHalf > 0 {
				fontSize = (float64(rtfStyle.FontSizeHalf) / 2.0) * gnCoordScale
			} else if field27, ok := firstNum(sub, 27); ok && field27 > 0 {
				// Field 10 is padding in GoodNotes data; field 27 is the
				// half-point size when RTF has no s.
				fontSize = (field27 / 2.0) * gnCoordScale
			}
			align := rtfStyle.Align
			if align != "center" && align != "right" {
				align = "left"
			}
			fontFamily := rtfStyle.FontFamily
			if fontFamily != "serif" && fontFamily != "rounded" {
				fontFamily = "sans"
			}
			color := rtfStyle.Color
			elems = append(elems, ParsedElement{
				PageIdx: pageIdx, ElemID: elemID, Kind: "text",
				Data: map[string]any{
					"id": elemID, "type": "text", "frame": frame, "text": text,
					"font": fontFamily, "font_size": fontSize,
					"color": []float64{color[0], color[1], color[2], color[3]},
					"align": align,
				},
				LWWCounter: counter, LWWHash: lwwHash,
			})
			if text != "" {
				texts = append(texts, text)
			}
		}
	}
	return elems, texts, warnings
}

func firstElementField(fs []pbField) (pbField, int, bool) {
	for _, f := range fs {
		if f.Wire != 2 {
			continue
		}
		switch f.Num {
		case 7, 1, 8, 21:
			return f, f.Num, true
		}
	}
	return pbField{}, 0, false
}

type gnTextField32RunStyle struct {
	fontName       string
	fontSize       float64 // GoodNotes internal units
	hasFontSize    bool
	textColor      [4]float64
	hasTextColor   bool
	markerColor    [4]float64
	hasMarkerColor bool
}

type gnTextField32RunSpan struct {
	startRune   int
	endRune     int
	markerColor [4]float64
}

type gnTextField32Result struct {
	textData    map[string]any
	markers     []map[string]any
	text        string
	markerLimit bool
}

type gnTextField32Status int

const (
	gnTextField32OK gnTextField32Status = iota
	gnTextField32Invalid
	gnTextField32Limit
)

type gnTextField32Budget struct {
	expanded zipReadBudget
	elements int
}

func newGNTextField32Budget() *gnTextField32Budget {
	return &gnTextField32Budget{expanded: zipReadBudget{limit: maxGNTextField32ExpandedTotal}}
}

func (b *gnTextField32Budget) reserveElement() bool {
	if b == nil {
		return true
	}
	if b.elements >= maxGNTextField32Elements {
		return false
	}
	b.elements++
	return true
}

func isFiniteFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func isValidGNExtent(v, max float64) bool {
	return isFiniteFloat(v) && v > 0 && v <= max
}

func isValidGNCoordinate(v, max float64) bool {
	return isFiniteFloat(v) && math.Abs(v) <= max
}

// parseGNTextField32 converts the GoodNotes 6 field 21 wrapper containing a
// field 32 text payload into the shared text element contract. Coordinates use
// the same GoodNotes units * 6/11 PDF pt top-left convention as parseGNFrame.
func parseGNTextField32(sub []pbField) (map[string]any, string, bool) {
	data, text, status := parseGNTextField32WithBudget(sub, newGNTextField32Budget())
	return data, text, status == gnTextField32OK
}

func parseGNTextField32WithBudget(sub []pbField, budget *gnTextField32Budget) (map[string]any, string, gnTextField32Status) {
	if len(sub) > maxGNTextField32WrapperFields {
		return nil, "", gnTextField32Invalid
	}
	var elemID string
	var posBytes, sizeBytes, f32Bytes []byte
	f32Present := false
	for i := range sub {
		f := pbFieldView{num: sub[i].Num, wire: sub[i].Wire, varint: sub[i].Varint, fixed32: sub[i].Fixed32, fixed64: sub[i].Fixed64, bytes: sub[i].Bytes}
		if f.wire != 2 {
			continue
		}
		switch f.num {
		case 1:
			if elemID == "" && len(f.bytes) <= maxGNTextField32FontNameLength {
				if s, ok := pbFieldViewAsString(f); ok {
					elemID = s
				}
			}
		case 20:
			if posBytes == nil {
				posBytes = f.bytes
			}
		case 21:
			if sizeBytes == nil {
				sizeBytes = f.bytes
			}
		case 32:
			if !f32Present {
				f32Bytes = f.bytes
				f32Present = true
			}
		}
	}
	res, status := parseGNTextField32Core(elemID, posBytes, sizeBytes, f32Bytes, f32Present, budget)
	return res.textData, res.text, status
}

const (
	maxGNTextField32WrapperFields = 64
	maxGNTextField32NestedFields  = 64
)

func pbFieldViewAsString(f pbFieldView) (string, bool) {
	return pbField{Num: f.num, Wire: f.wire, Varint: f.varint, Fixed32: f.fixed32, Fixed64: f.fixed64, Bytes: f.bytes}.asString()
}

func scanPBMessage(data []byte, maxFields int, fn func(pbFieldView) bool) bool {
	pos := 0
	count := 0
	for pos < len(data) {
		f, next, ok := nextPBField(data, pos)
		if !ok {
			return false
		}
		pos = next
		count++
		if count > maxFields {
			return false
		}
		if !fn(f) {
			return false
		}
	}
	return true
}

func scanGNWrapper21(data []byte) (elemID string, posBytes, sizeBytes, f32Bytes []byte, f32Present, ok bool) {
	ok = scanPBMessage(data, maxGNTextField32WrapperFields, func(f pbFieldView) bool {
		if f.wire != 2 {
			return true
		}
		switch f.num {
		case 1:
			if elemID == "" && len(f.bytes) <= maxGNTextField32FontNameLength {
				if s, okStr := pbFieldViewAsString(f); okStr {
					elemID = s
				}
			}
		case 20:
			if posBytes == nil {
				posBytes = f.bytes
			}
		case 21:
			if sizeBytes == nil {
				sizeBytes = f.bytes
			}
		case 32:
			if !f32Present {
				f32Bytes = f.bytes
				f32Present = true
			}
		}
		return true
	})
	return elemID, posBytes, sizeBytes, f32Bytes, f32Present, ok
}

func parseGNTextField32Core(elemID string, posData, sizeData, f32Data []byte, f32Present bool, budget *gnTextField32Budget) (gnTextField32Result, gnTextField32Status) {
	if budget == nil {
		budget = newGNTextField32Budget()
	}
	if !f32Present {
		return gnTextField32Result{}, gnTextField32Invalid
	}
	if !budget.reserveElement() {
		return gnTextField32Result{}, gnTextField32Limit
	}

	var textDataBytes, innerSizeBytes, styleBytes, insetBytes []byte
	var hasTextData, hasInnerSize, hasStyle, hasInsets bool
	if !scanPBMessage(f32Data, maxGNTextField32NestedFields, func(f pbFieldView) bool {
		if f.wire != 2 {
			return true
		}
		switch f.num {
		case 1:
			if !hasTextData {
				textDataBytes = f.bytes
				hasTextData = true
			}
		case 2:
			if !hasInnerSize {
				innerSizeBytes = f.bytes
				hasInnerSize = true
			}
		case 5:
			if !hasStyle {
				styleBytes = f.bytes
				hasStyle = true
			}
		case 10:
			if !hasInsets {
				insetBytes = f.bytes
				hasInsets = true
			}
		}
		return true
	}) {
		return gnTextField32Result{}, gnTextField32Invalid
	}

	// Frame: field 20 carries the outer top-left position, field 32.10
	// carries [left, top, right, bottom] insets, and field 32.2 carries the
	// inner text size. GoodNotes draws text in the inner frame, so the text
	// element frame excludes the padding. Field 21.2.1 stores the outer width
	// (inner width + left + right) and is only used as a fallback.
	if len(posData) == 0 || len(sizeData) == 0 {
		return gnTextField32Result{}, gnTextField32Invalid
	}
	var posOuter []byte
	var hasPosOuter bool
	if !scanPBMessage(posData, maxGNTextField32NestedFields, func(f pbFieldView) bool {
		if f.wire == 2 && f.num == 1 && !hasPosOuter {
			posOuter = f.bytes
			hasPosOuter = true
		}
		return true
	}) || !hasPosOuter {
		return gnTextField32Result{}, gnTextField32Invalid
	}
	var x, y float64
	var hasX, hasY bool
	if !scanPBMessage(posOuter, maxGNTextField32NestedFields, func(f pbFieldView) bool {
		if f.num == 1 && !hasX {
			if v, ok := f.floatValue(); ok {
				x = v
				hasX = true
			}
		} else if f.num == 2 && !hasY {
			if v, ok := f.floatValue(); ok {
				y = v
				hasY = true
			}
		}
		return true
	}) || !hasX || !hasY {
		return gnTextField32Result{}, gnTextField32Invalid
	}
	var outerSizeBytes []byte
	var hasOuterSize bool
	if !scanPBMessage(sizeData, maxGNTextField32NestedFields, func(f pbFieldView) bool {
		if f.wire == 2 && f.num == 2 && !hasOuterSize {
			outerSizeBytes = f.bytes
			hasOuterSize = true
		}
		return true
	}) {
		return gnTextField32Result{}, gnTextField32Invalid
	}
	var width float64
	if hasOuterSize {
		if !scanPBMessage(outerSizeBytes, maxGNTextField32NestedFields, func(f pbFieldView) bool {
			if f.num == 1 && width == 0 {
				if v, ok := f.floatValue(); ok {
					width = v
				}
			}
			return true
		}) {
			return gnTextField32Result{}, gnTextField32Invalid
		}
	}

	var innerW, innerH float64
	if hasInnerSize {
		var hasInnerW, hasInnerH bool
		if !scanPBMessage(innerSizeBytes, maxGNTextField32NestedFields, func(f pbFieldView) bool {
			if f.num == 1 && !hasInnerW {
				if v, ok := f.floatValue(); ok {
					innerW = v
					hasInnerW = true
				}
			} else if f.num == 2 && !hasInnerH {
				if v, ok := f.floatValue(); ok {
					innerH = v
					hasInnerH = true
				}
			}
			return true
		}) {
			return gnTextField32Result{}, gnTextField32Invalid
		}
	}
	var insets [4]float64
	if hasInsets {
		insetSet := [4]bool{}
		bad := false
		if !scanPBMessage(insetBytes, maxGNTextField32NestedFields, func(f pbFieldView) bool {
			if f.num < 1 || f.num > 4 || insetSet[f.num-1] {
				return true
			}
			v, ok := f.floatValue()
			if !ok {
				return true
			}
			if !isFiniteFloat(v) || v < 0 || v > maxGNTextField32GeometryPt {
				bad = true
				return false
			}
			insets[f.num-1] = v
			insetSet[f.num-1] = true
			return true
		}) || bad {
			return gnTextField32Result{}, gnTextField32Invalid
		}
	}
	if !isFiniteFloat(x) || !isFiniteFloat(y) || !isFiniteFloat(width) ||
		!isFiniteFloat(innerW) || !isFiniteFloat(innerH) {
		return gnTextField32Result{}, gnTextField32Invalid
	}
	// Field 32.10 is interpreted as [left, top, right, bottom]. The committed
	// fixtures use equal values on all four sides; the ordering is documented
	// in docs/import-formats.md.
	innerWidth := innerW
	if innerWidth <= 0 && width > 0 {
		innerWidth = width - insets[0] - insets[2]
	}
	innerHeight := innerH
	if !isFiniteFloat(width) || !isFiniteFloat(innerWidth) || !isFiniteFloat(innerHeight) ||
		innerWidth <= 0 || innerHeight <= 0 {
		return gnTextField32Result{}, gnTextField32Invalid
	}
	frame := []float64{
		(x + insets[0]) * gnCoordScale,
		(y + insets[1]) * gnCoordScale,
		innerWidth * gnCoordScale,
		innerHeight * gnCoordScale,
	}
	if !isValidGNCoordinate(frame[0], maxGNTextField32GeometryPt) ||
		!isValidGNCoordinate(frame[1], maxGNTextField32GeometryPt) ||
		!isValidGNExtent(frame[2], maxGNTextField32GeometryPt) ||
		!isValidGNExtent(frame[3], maxGNTextField32GeometryPt) {
		return gnTextField32Result{}, gnTextField32Invalid
	}

	// Text payload lives in field 32.1.2 as a bv41 LZ4-compressed protobuf
	// stream of repeated field 1 runs {1: text, 2: style}.
	var text string
	style := gnTextField32RunStyle{}
	var markerSpans []gnTextField32RunSpan
	var runeFontSizes []float64
	totalRunes := 0
	if hasTextData {
		var blobBytes []byte
		var hasBlob bool
		if !scanPBMessage(textDataBytes, maxGNTextField32NestedFields, func(f pbFieldView) bool {
			if f.wire == 2 && f.num == 2 && !hasBlob {
				blobBytes = f.bytes
				hasBlob = true
			}
			return true
		}) {
			return gnTextField32Result{}, gnTextField32Invalid
		}
		if hasBlob {
			raw, status := decodeGNTextBlobWithBudget(blobBytes, budget)
			switch status {
			case gnBlobLimit:
				return gnTextField32Result{}, gnTextField32Limit
			case gnBlobInvalid:
				return gnTextField32Result{}, gnTextField32Invalid
			}
			t, st, spans, sizes, runes, ok := parseGNTextFieldRuns(raw)
			if !ok {
				return gnTextField32Result{}, gnTextField32Invalid
			}
			text = t
			style = st
			markerSpans = spans
			runeFontSizes = sizes
			totalRunes = runes
		}
	}

	// Outer field 32.5.1 is a fallback single-run style attribute set.
	outerStyleFont := ""
	outerStyleSize := 0.0
	if hasStyle {
		var fontAttrsBytes []byte
		var hasFontAttrs bool
		if !scanPBMessage(styleBytes, maxGNTextField32NestedFields, func(f pbFieldView) bool {
			if f.wire == 2 && f.num == 1 && !hasFontAttrs {
				fontAttrsBytes = f.bytes
				hasFontAttrs = true
			}
			return true
		}) {
			return gnTextField32Result{}, gnTextField32Invalid
		}
		if hasFontAttrs {
			var hasFontName, hasStyleSize bool
			if !scanPBMessage(fontAttrsBytes, maxGNTextField32NestedFields, func(f pbFieldView) bool {
				if f.num == 30 && f.wire == 2 && !hasFontName {
					hasFontName = true
					if len(f.bytes) > maxGNTextField32FontNameLength {
						return false
					}
					if s, ok := pbFieldViewAsString(f); ok {
						outerStyleFont = s
					}
				} else if f.num == 40 && !hasStyleSize {
					if v, ok := f.floatValue(); ok {
						hasStyleSize = true
						if isFiniteFloat(v) && v > 0 && v <= maxGNTextField32FontSizeUnits*2 {
							outerStyleSize = v
						}
					}
				}
				return true
			}) {
				return gnTextField32Result{}, gnTextField32Invalid
			}
		}
	}

	fontFamily := rtfFontFamily(style.fontName)
	if style.fontName == "" {
		fontFamily = rtfFontFamily(outerStyleFont)
	}
	if fontFamily != "serif" && fontFamily != "rounded" {
		fontFamily = "sans"
	}
	fontSize := 12.0 * gnCoordScale
	if style.hasFontSize && style.fontSize > 0 {
		fontSize = style.fontSize * gnCoordScale
	} else if outerStyleSize > 0 {
		// Outer style field 40 is stored at twice the run size (half-points).
		fontSize = (outerStyleSize / 2.0) * gnCoordScale
	}
	if !isValidGNExtent(fontSize, maxGNTextField32FontSizePt) {
		return gnTextField32Result{}, gnTextField32Invalid
	}
	textColor := [4]float64{0, 0, 0, 1}
	if style.hasTextColor {
		textColor = style.textColor
	}
	markers, markerLimit := buildGNTextMarkersWithBudget(elemID, frame, text, fontSize, markerSpans, runeFontSizes, totalRunes, budget)
	// Alignment is not present in the field 32 payload, so text is always
	// left-aligned (documented in docs/import-formats.md).
	textData := map[string]any{
		"id": elemID, "type": "text", "frame": frame, "text": text,
		"font": fontFamily, "font_size": fontSize,
		"color": []float64{textColor[0], textColor[1], textColor[2], textColor[3]},
		"align": "left",
	}
	return gnTextField32Result{textData: textData, markers: markers, text: text, markerLimit: markerLimit}, gnTextField32OK
}

func formatGNColorKey(c [4]float64, present bool) string {
	if !present {
		return "-"
	}
	return strconv.FormatFloat(c[0], 'g', -1, 64) + "," +
		strconv.FormatFloat(c[1], 'g', -1, 64) + "," +
		strconv.FormatFloat(c[2], 'g', -1, 64) + "," +
		strconv.FormatFloat(c[3], 'g', -1, 64)
}

func buildGNTextMarkers(elemID string, frame []float64, text string, fontSize float64, spans []gnTextField32RunSpan, runeFontSizes []float64, totalRunes int) []map[string]any {
	markers, _ := buildGNTextMarkersWithBudget(elemID, frame, text, fontSize, spans, runeFontSizes, totalRunes, nil)
	return markers
}

func buildGNTextMarkersWithBudget(elemID string, frame []float64, text string, fontSize float64, spans []gnTextField32RunSpan, runeFontSizes []float64, totalRunes int, budget *gnTextField32Budget) ([]map[string]any, bool) {
	if len(spans) == 0 || totalRunes <= 0 || len(frame) != 4 || frame[2] <= 0 || frame[3] <= 0 {
		return nil, false
	}
	type markerGroup struct {
		startRune   int
		endRune     int
		markerColor [4]float64
	}
	var groups []markerGroup
	for _, span := range spans {
		if span.endRune <= span.startRune {
			continue
		}
		if n := len(groups); n > 0 &&
			groups[n-1].endRune == span.startRune &&
			groups[n-1].markerColor == span.markerColor {
			groups[n-1].endRune = span.endRune
			continue
		}
		groups = append(groups, markerGroup{
			startRune: span.startRune, endRune: span.endRune, markerColor: span.markerColor,
		})
	}
	if len(groups) == 0 {
		return nil, false
	}
	// The text element stores one font_size and the viewer/PDF export draw all
	// characters with it. Use that rendered size for the width estimate when
	// runs have mixed sizes; when every rune shares one size, use that size
	// (in normal imports it equals the stored dominant style size).
	effectiveFontSize := fontSize
	if len(runeFontSizes) == totalRunes && totalRunes > 0 && runeFontSizes[0] > 0 {
		uniform := true
		for _, size := range runeFontSizes[1:] {
			if size != runeFontSizes[0] {
				uniform = false
				break
			}
		}
		if uniform {
			effectiveFontSize = runeFontSizes[0] * gnCoordScale
		}
	}
	if effectiveFontSize <= 0 || !isFiniteFloat(effectiveFontSize) {
		effectiveFontSize = fontSize
	}
	if effectiveFontSize <= 0 || !isFiniteFloat(effectiveFontSize) {
		effectiveFontSize = 1
	}

	runes := []rune(text)
	useTextWidths := totalRunes > 0 && len(runes) == totalRunes
	type gnTextRunePos struct {
		line   int
		startX float64
		endX   float64
	}
	positions := make([]gnTextRunePos, totalRunes)
	lineCount := 1
	if useTextWidths {
		renderedFontSize := fontSize
		if renderedFontSize <= 0 || !isFiniteFloat(renderedFontSize) {
			renderedFontSize = effectiveFontSize
		}
		line := 0
		x := 0.0
		wrapX := 0.0
		for i, r := range runes {
			if r == '\n' {
				positions[i] = gnTextRunePos{line: line, startX: x, endX: x}
				line++
				x = 0
				wrapX = 0
				continue
			}
			advance := gnTextRuneAdvance(r, effectiveFontSize)
			wrapAdvance := gnTextRuneAdvance(r, renderedFontSize)
			if wrapX > 0 && wrapX+wrapAdvance > frame[2] {
				line++
				x = 0
				wrapX = 0
			}
			start := x
			x += advance
			wrapX += wrapAdvance
			positions[i] = gnTextRunePos{line: line, startX: start, endX: x}
		}
		lineCount = line + 1
	}

	lineHeight := effectiveFontSize * 1.25
	width := lineHeight
	if lineCount == 1 {
		width = frame[3]
	}
	if width > frame[3] {
		width = frame[3]
	}
	if width <= 0 || !isFiniteFloat(width) {
		width = effectiveFontSize
	}
	if width <= 0 || !isFiniteFloat(width) {
		width = 1
	}
	lineY := func(line int) float64 {
		if lineCount == 1 {
			return frame[1] + frame[3]/2.0
		}
		y := frame[1] + float64(line)*lineHeight + width/2.0
		minY := frame[1] + width/2.0
		maxY := frame[1] + frame[3] - width/2.0
		if maxY < minY {
			maxY = minY
		}
		if y < minY {
			y = minY
		}
		if y > maxY {
			y = maxY
		}
		return y
	}

	frameLeft := frame[0]
	frameRight := frame[0] + frame[2]
	markers := make([]map[string]any, 0, len(groups))
	markerSeq := 0
	emit := func(x1, x2, y float64, color [4]float64) bool {
		if x1 < frameLeft {
			x1 = frameLeft
		}
		if x1 > frameRight {
			x1 = frameRight
		}
		if x2 < frameLeft {
			x2 = frameLeft
		}
		if x2 > frameRight {
			x2 = frameRight
		}
		if x2 <= x1 || !isFiniteFloat(x1) || !isFiniteFloat(x2) || !isFiniteFloat(y) {
			return true
		}
		if budget != nil && !budget.reserveElement() {
			return false
		}
		markerID := uuid.NewSHA1(uuid.NameSpaceURL, []byte(elemID+"#marker#"+strconv.Itoa(markerSeq))).String()
		markerSeq++
		markers = append(markers, map[string]any{
			"id": markerID, "type": "stroke", "tool": "marker",
			"color":  []float64{color[0], color[1], color[2], color[3]},
			"width":  width,
			"points": [][]float64{{x1, y, 1.0}, {x2, y, 1.0}},
		})
		return true
	}
	for _, group := range groups {
		start := group.startRune
		end := group.endRune
		if start < 0 {
			start = 0
		}
		if end > totalRunes {
			end = totalRunes
		}
		if !useTextWidths || end <= start {
			x1 := frameLeft + frame[2]*float64(start)/float64(totalRunes)
			x2 := frameLeft + frame[2]*float64(end)/float64(totalRunes)
			if !emit(x1, x2, lineY(0), group.markerColor) {
				return markers, true
			}
			continue
		}
		segStart := -1
		segLine := -1
		for i := start; i < end; i++ {
			if runes[i] == '\n' {
				if segStart >= 0 {
					x1 := frameLeft + positions[segStart].startX
					x2 := frameLeft + positions[i-1].endX
					if !emit(x1, x2, lineY(segLine), group.markerColor) {
						return markers, true
					}
					segStart = -1
				}
				continue
			}
			line := positions[i].line
			if segStart >= 0 && line != segLine {
				x1 := frameLeft + positions[segStart].startX
				x2 := frameLeft + positions[i-1].endX
				if !emit(x1, x2, lineY(segLine), group.markerColor) {
					return markers, true
				}
				segStart = -1
			}
			if segStart < 0 {
				segStart = i
				segLine = line
			}
		}
		if segStart >= 0 {
			x1 := frameLeft + positions[segStart].startX
			x2 := frameLeft + positions[end-1].endX
			if !emit(x1, x2, lineY(segLine), group.markerColor) {
				return markers, true
			}
		}
	}
	if len(markers) == 0 {
		return nil, false
	}
	return markers, false
}

type gnBlobStatus int

const (
	gnBlobOK gnBlobStatus = iota
	gnBlobInvalid
	gnBlobLimit
)

func decodeGNTextBlob(blob []byte) ([]byte, bool) {
	out, status := decodeGNTextBlobWithBudget(blob, nil)
	return out, status == gnBlobOK
}

func decodeGNTextBlobWithBudget(blob []byte, budget *gnTextField32Budget) ([]byte, gnBlobStatus) {
	if len(blob) < 16 || string(blob[:4]) != "bv41" || string(blob[len(blob)-4:]) != "bv4$" {
		return nil, gnBlobInvalid
	}
	usize32 := binary.LittleEndian.Uint32(blob[4:8])
	csize32 := binary.LittleEndian.Uint32(blob[8:12])
	if usize32 == 0 || usize32 > maxGNTextBlobDecodedSize || csize32 == 0 {
		return nil, gnBlobInvalid
	}
	if uint64(csize32) != uint64(len(blob)-16) {
		return nil, gnBlobInvalid
	}
	usize := int(usize32)
	// LZ4 worst-case compressed size is about input + input/255 + header.
	if int64(csize32) > int64(usize)+int64(usize)/255+64 {
		return nil, gnBlobInvalid
	}
	// Reserve the declared expansion before attempting decompression so that
	// repeated failing attempts cannot bypass the archive budget.
	if budget != nil && !budget.expanded.tryConsume(int64(usize)) {
		return nil, gnBlobLimit
	}
	out, ok := decompressLZ4Block(blob[12:12+int(csize32)], usize)
	if !ok {
		return nil, gnBlobInvalid
	}
	return out, gnBlobOK
}

func growLZ4Output(out *[]byte, need, limit int) bool {
	if need < 0 || need > limit {
		return false
	}
	if need <= cap(*out) {
		*out = (*out)[:need]
		return true
	}
	newCap := cap(*out) * 2
	if newCap < 256 {
		newCap = 256
	}
	if newCap < need {
		newCap = need
	}
	if newCap > limit {
		newCap = limit
	}
	if newCap < need {
		newCap = need
	}
	next := make([]byte, len(*out), newCap)
	copy(next, *out)
	*out = next[:need]
	return true
}

func decompressLZ4Block(src []byte, size int) ([]byte, bool) {
	if size <= 0 || size > maxGNTextBlobDecodedSize || len(src) == 0 {
		return nil, false
	}
	var out []byte
	for i := 0; i < len(src); {
		token := src[i]
		i++
		litLen := int(token >> 4)
		if litLen == 15 {
			for {
				if i >= len(src) {
					return nil, false
				}
				b := int(src[i])
				i++
				litLen += b
				if b != 255 {
					break
				}
			}
		}
		if litLen < 0 || i+litLen > len(src) {
			return nil, false
		}
		base := len(out)
		if !growLZ4Output(&out, base+litLen, size) {
			return nil, false
		}
		copy(out[base:], src[i:i+litLen])
		i += litLen
		if i >= len(src) {
			break
		}
		if i+2 > len(src) {
			return nil, false
		}
		offset := int(src[i]) | int(src[i+1])<<8
		i += 2
		if offset == 0 || offset > len(out) {
			return nil, false
		}
		matchLen := int(token & 0x0f)
		if matchLen == 15 {
			for {
				if i >= len(src) {
					return nil, false
				}
				b := int(src[i])
				i++
				matchLen += b
				if b != 255 {
					break
				}
			}
		}
		matchLen += 4
		base = len(out)
		if !growLZ4Output(&out, base+matchLen, size) {
			return nil, false
		}
		for k := 0; k < matchLen; k++ {
			out[base+k] = out[base+k-offset]
		}
	}
	if len(out) != size {
		return nil, false
	}
	return out, true
}

type pbFieldView struct {
	num     int
	wire    int
	varint  uint64
	fixed32 uint32
	fixed64 uint64
	bytes   []byte
}

func nextPBField(data []byte, pos int) (pbFieldView, int, bool) {
	if pos < 0 || pos >= len(data) {
		return pbFieldView{}, 0, false
	}
	tag, n := binary.Uvarint(data[pos:])
	if n <= 0 {
		return pbFieldView{}, 0, false
	}
	pos += n
	num := int(tag >> 3)
	wire := int(tag & 7)
	if num <= 0 {
		return pbFieldView{}, 0, false
	}
	f := pbFieldView{num: num, wire: wire}
	switch wire {
	case 0:
		v, n := binary.Uvarint(data[pos:])
		if n <= 0 {
			return pbFieldView{}, 0, false
		}
		f.varint = v
		pos += n
	case 1:
		if pos+8 > len(data) {
			return pbFieldView{}, 0, false
		}
		f.fixed64 = binary.LittleEndian.Uint64(data[pos : pos+8])
		pos += 8
	case 2:
		l, n := binary.Uvarint(data[pos:])
		if n <= 0 || l > uint64(len(data)-pos-n) {
			return pbFieldView{}, 0, false
		}
		pos += n
		f.bytes = data[pos : pos+int(l)]
		pos += int(l)
	case 5:
		if pos+4 > len(data) {
			return pbFieldView{}, 0, false
		}
		f.fixed32 = binary.LittleEndian.Uint32(data[pos : pos+4])
		pos += 4
	default:
		return pbFieldView{}, 0, false
	}
	return f, pos, true
}

func (f pbFieldView) floatValue() (float64, bool) {
	switch f.wire {
	case 0:
		return float64(f.varint), true
	case 1:
		return math.Float64frombits(f.fixed64), true
	case 5:
		return float64(math.Float32frombits(f.fixed32)), true
	}
	return 0, false
}

func parseGNTextRuns(raw []byte) (string, gnTextField32RunStyle, bool) {
	text, style, _, _, _, ok := parseGNTextFieldRuns(raw)
	return text, style, ok
}

func parseGNTextFieldRuns(raw []byte) (string, gnTextField32RunStyle, []gnTextField32RunSpan, []float64, int, bool) {
	if len(raw) == 0 || len(raw) > maxGNTextBlobDecodedSize {
		return "", gnTextField32RunStyle{}, nil, nil, 0, false
	}
	type styleAccum struct {
		style  gnTextField32RunStyle
		family string
		weight int
		order  int
	}
	var accum []styleAccum
	byKey := map[string]int{}
	var b strings.Builder
	var spans []gnTextField32RunSpan
	var runeFontSizes []float64
	totalText := 0
	totalRunes := 0
	runCount := 0
	fieldCount := 0
	for pos := 0; pos < len(raw); {
		f, next, ok := nextPBField(raw, pos)
		if !ok {
			return "", gnTextField32RunStyle{}, nil, nil, 0, false
		}
		pos = next
		fieldCount++
		if fieldCount > maxGNTextField32TopFields {
			return "", gnTextField32RunStyle{}, nil, nil, 0, false
		}
		if f.num != 1 || f.wire != 2 {
			continue
		}
		runCount++
		if runCount > maxGNTextField32Runs {
			return "", gnTextField32RunStyle{}, nil, nil, 0, false
		}
		runText, st, hasStyle, ok := parseGNTextRun(f.bytes)
		if !ok {
			return "", gnTextField32RunStyle{}, nil, nil, 0, false
		}
		if len(runText) > maxGNTextField32RunLength {
			return "", gnTextField32RunStyle{}, nil, nil, 0, false
		}
		totalText += len(runText)
		if totalText > maxGNTextBlobDecodedSize {
			return "", gnTextField32RunStyle{}, nil, nil, 0, false
		}
		runTextSanitized := textsanitize.String(string(runText))
		runBytes := []byte(runTextSanitized)
		runRunes := utf8.RuneCount(runBytes)
		runFontSize := 0.0
		if hasStyle && st.hasFontSize && isFiniteFloat(st.fontSize) && st.fontSize > 0 {
			runFontSize = st.fontSize
		}
		for range runTextSanitized {
			runeFontSizes = append(runeFontSizes, runFontSize)
		}
		if hasStyle && st.hasMarkerColor && runRunes > 0 {
			spans = append(spans, gnTextField32RunSpan{
				startRune:   totalRunes,
				endRune:     totalRunes + runRunes,
				markerColor: st.markerColor,
			})
		}
		totalRunes += runRunes
		b.WriteString(runTextSanitized)
		weight := visibleRuneCount(runBytes)
		if weight == 0 {
			continue
		}
		if !hasStyle {
			st = gnTextField32RunStyle{}
		}
		family := rtfFontFamily(st.fontName)
		key := st.fontName + "|" + strconv.FormatBool(st.hasFontSize) + "|" +
			strconv.FormatFloat(st.fontSize, 'g', -1, 64) + "|" + family + "|" +
			formatGNColorKey(st.textColor, st.hasTextColor) + "|" +
			formatGNColorKey(st.markerColor, st.hasMarkerColor)
		idx, ok := byKey[key]
		if !ok {
			idx = len(accum)
			byKey[key] = idx
			accum = append(accum, styleAccum{style: st, family: family, order: idx})
		}
		accum[idx].weight += weight
	}
	sanitized := textsanitize.String(b.String())
	runes := []rune(sanitized)
	trimStart := 0
	for trimStart < len(runes) && unicode.IsSpace(runes[trimStart]) {
		trimStart++
	}
	trimEnd := len(runes)
	for trimEnd > trimStart && unicode.IsSpace(runes[trimEnd-1]) {
		trimEnd--
	}
	visibleRunes := trimEnd - trimStart
	adjusted := make([]gnTextField32RunSpan, 0, len(spans))
	for _, span := range spans {
		start := span.startRune - trimStart
		end := span.endRune - trimStart
		if start < 0 {
			start = 0
		}
		if end > visibleRunes {
			end = visibleRunes
		}
		if end <= start || end <= 0 || start >= visibleRunes {
			continue
		}
		span.startRune = start
		span.endRune = end
		adjusted = append(adjusted, span)
	}
	text := strings.TrimSpace(sanitized)
	if len(runeFontSizes) != len(runes) {
		runeFontSizes = nil
	}
	var trimmedFontSizes []float64
	if runeFontSizes != nil && visibleRunes > 0 {
		trimmedFontSizes = append([]float64(nil), runeFontSizes[trimStart:trimEnd]...)
	}
	if len(accum) == 0 {
		return text, gnTextField32RunStyle{}, adjusted, trimmedFontSizes, visibleRunes, true
	}
	best := accum[0]
	for _, candidate := range accum[1:] {
		if candidate.weight > best.weight || (candidate.weight == best.weight && candidate.order < best.order) {
			best = candidate
		}
	}
	return text, best.style, adjusted, trimmedFontSizes, visibleRunes, true
}

func gnTextRuneAdvance(r rune, fontSize float64) float64 {
	if r == '\n' || r == '\r' || r == '\t' {
		return 0
	}
	if isGNTextWideRune(r) {
		return fontSize
	}
	if unicode.IsSpace(r) {
		return fontSize * 0.3
	}
	return fontSize * 0.5
}

func isGNTextWideRune(r rune) bool {
	switch {
	case r >= 0x1100 && r <= 0x115f,
		r == 0x2329, r == 0x232a,
		r >= 0x2e80 && r <= 0xa4cf && r != 0x303f,
		r >= 0xac00 && r <= 0xd7a3,
		r >= 0xf900 && r <= 0xfaff,
		r >= 0xfe10 && r <= 0xfe19,
		r >= 0xfe30 && r <= 0xfe6f,
		r >= 0xff00 && r <= 0xff60,
		r >= 0xffe0 && r <= 0xffe6,
		r >= 0x1f300 && r <= 0x1faff,
		r >= 0x20000 && r <= 0x3fffd:
		return true
	}
	return false
}

func parseGNColorRGBA(data []byte) ([4]float64, bool) {
	c := [4]float64{0, 0, 0, 1}
	seen := [4]bool{}
	bad := false
	if !scanPBMessage(data, maxGNTextField32NestedFields, func(f pbFieldView) bool {
		if f.num < 1 || f.num > 4 || seen[f.num-1] {
			return true
		}
		v, ok := f.floatValue()
		if !ok {
			return true
		}
		if !isFiniteFloat(v) || v < 0 || v > 1 {
			bad = true
			return false
		}
		c[f.num-1] = v
		seen[f.num-1] = true
		return true
	}) || bad {
		return [4]float64{}, false
	}
	return c, true
}

func visibleRuneCount(b []byte) int {
	weight := 0
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if size <= 0 {
			break
		}
		if !unicode.IsSpace(r) {
			weight++
		}
		b = b[size:]
	}
	return weight
}

func parseGNTextRun(run []byte) ([]byte, gnTextField32RunStyle, bool, bool) {
	var text []byte
	var styleBytes []byte
	hasText := false
	hasStyleField := false
	fieldCount := 0
	for pos := 0; pos < len(run); {
		f, next, ok := nextPBField(run, pos)
		if !ok {
			return nil, gnTextField32RunStyle{}, false, false
		}
		pos = next
		fieldCount++
		if fieldCount > maxGNTextField32RunFields {
			return nil, gnTextField32RunStyle{}, false, false
		}
		if f.wire != 2 {
			continue
		}
		if f.num == 1 && !hasText {
			text = f.bytes
			hasText = true
		} else if f.num == 2 && !hasStyleField {
			styleBytes = f.bytes
			hasStyleField = true
		}
	}
	if !hasStyleField {
		return text, gnTextField32RunStyle{}, false, true
	}
	st, ok := parseGNTextRunStyle(styleBytes)
	if !ok {
		return nil, gnTextField32RunStyle{}, false, false
	}
	return text, st, true, true
}

func parseGNTextRunStyle(style []byte) (gnTextField32RunStyle, bool) {
	var st gnTextField32RunStyle
	fieldCount := 0
	for pos := 0; pos < len(style); {
		f, next, ok := nextPBField(style, pos)
		if !ok {
			return gnTextField32RunStyle{}, false
		}
		pos = next
		fieldCount++
		if fieldCount > maxGNTextField32StyleFields {
			return gnTextField32RunStyle{}, false
		}
		switch {
		case f.num == 3 && f.wire == 2 && !st.hasTextColor:
			c, ok := parseGNColorRGBA(f.bytes)
			if !ok {
				return gnTextField32RunStyle{}, false
			}
			st.textColor = c
			st.hasTextColor = true
		case f.num == 5 && f.wire == 2 && !st.hasMarkerColor:
			c, ok := parseGNColorRGBA(f.bytes)
			if !ok {
				return gnTextField32RunStyle{}, false
			}
			st.markerColor = c
			st.hasMarkerColor = true
		case f.num == 30 && f.wire == 2 && st.fontName == "":
			if len(f.bytes) > maxGNTextField32FontNameLength {
				return gnTextField32RunStyle{}, false
			}
			if !utf8.Valid(f.bytes) {
				return gnTextField32RunStyle{}, false
			}
			st.fontName = string(f.bytes)
		case f.num == 40 && !st.hasFontSize:
			v, ok := f.floatValue()
			if !ok || !isFiniteFloat(v) || v <= 0 || v > maxGNTextField32FontSizeUnits {
				return gnTextField32RunStyle{}, false
			}
			st.fontSize = v
			st.hasFontSize = true
		}
	}
	return st, true
}

func colorFromFields(fs []pbField, num int) [4]float64 {
	c := [4]float64{0, 0, 0, 1}
	f := firstField(fs, num)
	if f == nil || f.Wire != 2 {
		return c
	}
	sub, err := parsePBFields(f.Bytes)
	if err != nil {
		return c
	}
	for i := 1; i <= 4; i++ {
		if cf := firstField(sub, i); cf != nil {
			if v, ok := cf.asDouble(); ok {
				if i == 4 {
					c[3] = v
				} else {
					c[i-1] = v
				}
			}
		}
	}
	return c
}

func parseGNFrame(sub []pbField) ([]float64, bool) {
	// Field 2 is the absolute top-left frame; field 3 is a center-based frame
	// kept by older GoodNotes clients (for example field 1 images in
	// goodnotes-test2.goodnotes). Prefer field 2 when both are present.
	frameField := firstField(sub, 2)
	centerBased := false
	if frameField == nil || frameField.Wire != 2 {
		frameField = firstField(sub, 3)
		centerBased = true
	}
	return parseGNFrameField(frameField, centerBased)
}

// parseGNTextFrame reads the inner text frame of a field 8 text box. Unlike
// other element kinds, field 8 stores the outer padded frame in field 2 and
// the absolute top-left inner text frame in field 3 (x/y shifted by insets,
// width/height shrunk by them); field 3 is not center-based here. A malformed
// or out-of-range field 3 falls back to field 2.
func parseGNTextFrame(sub []pbField) ([]float64, bool) {
	for _, num := range []int{3, 2} {
		frameField := firstField(sub, num)
		if frameField == nil || frameField.Wire != 2 {
			continue
		}
		frame, ok := parseGNFrameField(frameField, false)
		if !ok ||
			!isValidGNCoordinate(frame[0], maxGNTextField32GeometryPt) ||
			!isValidGNCoordinate(frame[1], maxGNTextField32GeometryPt) ||
			!isValidGNExtent(frame[2], maxGNTextField32GeometryPt) ||
			!isValidGNExtent(frame[3], maxGNTextField32GeometryPt) {
			continue
		}
		return frame, true
	}
	return nil, false
}

func parseGNFrameField(frameField *pbField, centerBased bool) ([]float64, bool) {
	if frameField == nil || frameField.Wire != 2 {
		return nil, false
	}
	ffs, err := parsePBFields(frameField.Bytes)
	if err != nil {
		return nil, false
	}
	pos1 := firstField(ffs, 1)
	size2 := firstField(ffs, 2)
	if pos1 == nil || size2 == nil || pos1.Wire != 2 || size2.Wire != 2 {
		return nil, false
	}
	pfs, err := parsePBFields(pos1.Bytes)
	if err != nil {
		return nil, false
	}
	sfs, err := parsePBFields(size2.Bytes)
	if err != nil {
		return nil, false
	}
	x, okx := firstNum(pfs, 1)
	y, oky := firstNum(pfs, 2)
	w, okw := firstNum(sfs, 1)
	h, okh := firstNum(sfs, 2)
	if !okx || !oky || !okw || !okh {
		return nil, false
	}
	if centerBased {
		x -= w / 2
		y -= h / 2
	}
	return []float64{x * gnCoordScale, y * gnCoordScale, w * gnCoordScale, h * gnCoordScale}, true
}

const (
	bv41MaxStep   = 50.0
	bv41MarkerWin = 80
)

// parseBV41 decodes GoodNotes bv41 stroke blobs. It follows the reference
// decoder: raw strokes are one continuous float32 (x,y) segment after vA(f),
// tightly synchronized by coordinate range and neighbor distance; packed
// strokes use only their readable endpoints; blobs without two points return
// no points so the caller skips them.
func parseBV41(blob []byte) ([][2]float64, float64) {
	if len(blob) == 0 || !bytes.HasPrefix(blob, []byte("bv41")) {
		return nil, 0
	}
	va := bytes.Index(blob, []byte("vA(f)"))
	if va < 0 {
		return nil, 0
	}
	var penWidth float64
	if va+12 <= len(blob) && blob[va+5] == 0 && blob[va+6] == 2 && blob[va+7] == 0 {
		penWidth = float64(math.Float32frombits(binary.LittleEndian.Uint32(blob[va+8 : va+12])))
		if math.IsNaN(penWidth) || math.IsInf(penWidth, 0) || penWidth < 0 || penWidth > 10000 {
			penWidth = 0
		}
	}
	if segs := extractBV41Segments(blob, 2); len(segs) > 0 {
		var pts [][2]float64
		for _, seg := range segs {
			pts = append(pts, seg...)
		}
		return pts, penWidth
	}
	if a, ok := firstBV41CoordPair(blob, va+5, 160); ok {
		if b, ok := firstBV41CoordPair(blob, len(blob)-18, 30); ok {
			if a == b {
				return [][2]float64{a}, penWidth
			}
			return [][2]float64{a, b}, penWidth
		}
	}
	return nil, penWidth
}

func bv41IsCoord(f float32) bool {
	v := float64(f)
	return v >= 10.0 && v <= 1300.0
}

func bv41FloatAt(blob []byte, off int) float32 {
	return math.Float32frombits(binary.LittleEndian.Uint32(blob[off : off+4]))
}

func extractBV41Segments(blob []byte, minLen int) [][][2]float64 {
	va := bytes.Index(blob, []byte("vA(f)"))
	if va < 0 {
		return nil
	}
	startAt := va + 5
	end := len(blob) - 4
	if end < startAt {
		return nil
	}
	start := -1
	for k := startAt; k < end-8; k++ {
		x, y := bv41FloatAt(blob, k), bv41FloatAt(blob, k+4)
		if bv41IsCoord(x) && bv41IsCoord(y) {
			start = k
			break
		}
	}
	if start < 0 {
		return nil
	}
	pts := [][2]float64{{float64(bv41FloatAt(blob, start)), float64(bv41FloatAt(blob, start+4))}}
	last := pts[0]
	j := start + 8
	for j <= end-8 {
		found := false
		var nextJ int
		var nextX, nextY float64
		for off := 0; off < bv41MarkerWin; off++ {
			jj := j + off
			if jj > end-8 {
				break
			}
			xx, yy := bv41FloatAt(blob, jj), bv41FloatAt(blob, jj+4)
			if bv41IsCoord(xx) && bv41IsCoord(yy) && math.Abs(float64(xx)-last[0])+math.Abs(float64(yy)-last[1]) <= bv41MaxStep {
				nextJ = jj
				nextX = float64(xx)
				nextY = float64(yy)
				found = true
				break
			}
		}
		if !found {
			break
		}
		pts = append(pts, [2]float64{nextX, nextY})
		last = [2]float64{nextX, nextY}
		j = nextJ + 8
	}
	if len(pts) < minLen {
		return nil
	}
	return [][][2]float64{pts}
}

func firstBV41CoordPair(blob []byte, start, span int) ([2]float64, bool) {
	for off := 0; off < span; off++ {
		k := start + off
		if k < 0 || k+8 > len(blob) {
			continue
		}
		x, y := bv41FloatAt(blob, k), bv41FloatAt(blob, k+4)
		if bv41IsCoord(x) && bv41IsCoord(y) {
			return [2]float64{float64(x), float64(y)}, true
		}
	}
	return [2]float64{}, false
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
		if strings.Contains(name, "//") || strings.HasPrefix(name, "./") {
			return nil, fmt.Errorf("%w: non-canonical path %q", ErrInvalidArchive, name)
		}
		if _, dup := entries[name]; dup {
			return nil, fmt.Errorf("%w: duplicate entry %q", ErrInvalidArchive, name)
		}
		if f.UncompressedSize64 > maxZipFileSize {
			return nil, fmt.Errorf("%w: file too large %q", ErrInvalidArchive, name)
		}
		total += f.UncompressedSize64
		if total > uint64(maxZipTotalUnpacked) {
			return nil, fmt.Errorf("%w: archive too large", ErrInvalidArchive)
		}
		entries[name] = f
	}
	return entries, nil
}

type rtfTextPiece struct {
	font         int
	raw          []byte
	text         string
	fontSizeHalf int
	hasFontSize  bool
	colorIndex   int
	hasColor     bool
	align        string
}

type rtfParseState struct {
	font         int
	uc           int
	fontSizeHalf int
	hasFontSize  bool
	colorIndex   int
	hasColor     bool
	align        string
}

type rtfFallbackCandidate struct {
	name string
	enc  encoding.Encoding
}

var rtfFallbackCandidates = []rtfFallbackCandidate{
	{"utf-8", xunicode.UTF8},
	{"shift_jis", japanese.ShiftJIS},
	{"euc-jp", japanese.EUCJP},
	{"windows-1252", charmap.Windows1252},
	{"gbk", simplifiedchinese.GBK},
	{"big5", traditionalchinese.Big5},
	{"euc-kr", korean.EUCKR},
}

func rtfCharsetEncoding(charset int) (encoding.Encoding, bool) {
	switch charset {
	case 0, 1:
		return charmap.Windows1252, true
	case 77:
		return charmap.Macintosh, true
	case 128:
		return japanese.ShiftJIS, true
	case 129:
		return korean.EUCKR, true
	case 134:
		return simplifiedchinese.GBK, true
	case 136:
		return traditionalchinese.Big5, true
	case 161:
		return charmap.Windows1253, true
	case 162:
		return charmap.Windows1254, true
	case 163:
		return charmap.Windows1258, true
	case 177:
		return charmap.Windows1255, true
	case 178:
		return charmap.Windows1256, true
	case 186:
		return charmap.Windows1257, true
	case 204:
		return charmap.Windows1251, true
	case 222:
		return charmap.Windows874, true
	case 238:
		return charmap.Windows1250, true
	default:
		return nil, false
	}
}

func isRTFAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func findMatchingRTFBrace(s string, start int) int {
	depth := 0
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i+1 < len(s) {
				i++
			}
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

type rtfFontDef struct {
	Name       string
	Charset    int
	HasCharset bool
}

type rtfColor struct {
	R uint8
	G uint8
	B uint8
}

func parseRTFFonts(rtf string) map[int]rtfFontDef {
	out := make(map[int]rtfFontDef)
	search := 0
	for {
		idx := strings.Index(rtf[search:], `\fonttbl`)
		if idx < 0 {
			break
		}
		idx += search
		open := strings.LastIndex(rtf[:idx], "{")
		if open < 0 {
			search = idx + len(`\fonttbl`)
			continue
		}
		close := findMatchingRTFBrace(rtf, open)
		if close < 0 {
			close = len(rtf)
		}
		scanRTFFontTable(rtf[idx+len(`\fonttbl`):close], out)
		search = close + 1
		if search >= len(rtf) {
			break
		}
	}
	return out
}

func scanRTFFontTable(s string, out map[int]rtfFontDef) {
	current := -1
	var name strings.Builder
	flush := func() {
		if current >= 0 {
			def := out[current]
			if trimmed := strings.TrimSpace(name.String()); trimmed != "" {
				def.Name = trimmed
			}
			out[current] = def
		}
		current = -1
		name.Reset()
	}
	for i := 0; i < len(s); {
		c := s[i]
		if c == '\\' {
			i++
			if i >= len(s) {
				break
			}
			if s[i] == '\'' && i+3 < len(s) {
				i += 4
				continue
			}
			if !isRTFAlpha(s[i]) {
				i++
				continue
			}
			start := i
			for i < len(s) && isRTFAlpha(s[i]) {
				i++
			}
			word := s[start:i]
			sign := 1
			if i < len(s) && s[i] == '-' {
				sign = -1
				i++
			}
			digitStart := i
			value := 0
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				value = value*10 + int(s[i]-'0')
				i++
			}
			hasValue := i > digitStart
			if hasValue {
				value *= sign
			}
			if i < len(s) && s[i] == ' ' {
				i++
			}
			switch {
			case word == "f" && hasValue:
				if current >= 0 {
					flush()
				}
				current = value
				if _, ok := out[current]; !ok {
					out[current] = rtfFontDef{}
				}
			case word == "fcharset" && hasValue && current >= 0:
				def := out[current]
				def.Charset = value
				def.HasCharset = true
				out[current] = def
			}
			continue
		}
		i++
		if c == ';' {
			flush()
			continue
		}
		if c == '{' || c == '}' || c == '\r' || c == '\n' {
			continue
		}
		if current >= 0 {
			name.WriteByte(c)
		}
	}
	flush()
}

func parseRTFColorTable(rtf string) []rtfColor {
	idx := strings.Index(rtf, `\colortbl`)
	if idx < 0 {
		return nil
	}
	open := strings.LastIndex(rtf[:idx], "{")
	if open < 0 {
		return nil
	}
	close := findMatchingRTFBrace(rtf, open)
	if close < 0 {
		close = len(rtf)
	}
	body := rtf[idx+len(`\colortbl`) : close]
	var out []rtfColor
	r, g, b := 0, 0, 0
	for i := 0; i < len(body); {
		if body[i] == '\\' {
			i++
			if i >= len(body) {
				break
			}
			if !isRTFAlpha(body[i]) {
				i++
				continue
			}
			start := i
			for i < len(body) && isRTFAlpha(body[i]) {
				i++
			}
			word := body[start:i]
			sign := 1
			if i < len(body) && body[i] == '-' {
				sign = -1
				i++
			}
			digitStart := i
			value := 0
			for i < len(body) && body[i] >= '0' && body[i] <= '9' {
				value = value*10 + int(body[i]-'0')
				i++
			}
			hasValue := i > digitStart
			if hasValue {
				value *= sign
			}
			if i < len(body) && body[i] == ' ' {
				i++
			}
			if hasValue {
				switch word {
				case "red":
					r = value
				case "green":
					g = value
				case "blue":
					b = value
				}
			}
			continue
		}
		if body[i] == ';' {
			out = append(out, rtfColor{R: clampRTFColor(r), G: clampRTFColor(g), B: clampRTFColor(b)})
			r, g, b = 0, 0, 0
		}
		i++
	}
	return out
}

func clampRTFColor(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func resolveRTFColor(colors []rtfColor, index int) [4]float64 {
	if index <= 0 || index >= len(colors) {
		return [4]float64{0, 0, 0, 1}
	}
	c := colors[index]
	return [4]float64{float64(c.R) / 255.0, float64(c.G) / 255.0, float64(c.B) / 255.0, 1}
}

func rtfFontFamily(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return "sans"
	}
	roundedMarkers := []string{
		"hiramaru", "hiragino maru", "maru gothic", "ヒラギノ丸", "丸ゴ",
		"rounded", "m plus rounded",
	}
	for _, marker := range roundedMarkers {
		if strings.Contains(lower, marker) {
			return "rounded"
		}
	}
	serifMarkers := []string{
		"mincho", "hiramin", "hiragino min", "yu min", "yumin", "ms mincho",
		"ms pmincho", "serif", "times", "georgia", "cambria", "garamond",
		"palatino", "book antiqua", "bookman", "century schoolbook", "batang",
		"simsun", "songti", "source han serif", "noto serif", "roman", "明朝",
	}
	for _, marker := range serifMarkers {
		if strings.Contains(lower, marker) {
			return "serif"
		}
	}
	return "sans"
}

func parseRTFPieces(rtf string) []rtfTextPiece {
	var pieces []rtfTextPiece
	state := rtfParseState{font: 0, uc: 1}
	var stack []rtfParseState
	depth := 0
	skipDepth := -1
	var raw []byte
	var rawStyle rtfTextPiece
	var pendingHigh uint16
	hasPendingHigh := false

	styled := func() rtfTextPiece {
		return rtfTextPiece{
			font:         state.font,
			fontSizeHalf: state.fontSizeHalf,
			hasFontSize:  state.hasFontSize,
			colorIndex:   state.colorIndex,
			hasColor:     state.hasColor,
			align:        state.align,
		}
	}
	flushRaw := func() {
		if len(raw) == 0 {
			return
		}
		piece := rawStyle
		piece.raw = append([]byte(nil), raw...)
		pieces = append(pieces, piece)
		raw = nil
	}
	flushPendingHigh := func() {
		if !hasPendingHigh {
			return
		}
		hasPendingHigh = false
		flushRaw()
		piece := styled()
		piece.text = "\uFFFD"
		pieces = append(pieces, piece)
	}
	appendText := func(text string) {
		flushRaw()
		piece := styled()
		piece.text = text
		pieces = append(pieces, piece)
	}
	appendRaw := func(b byte) {
		flushPendingHigh()
		if len(raw) == 0 {
			rawStyle = styled()
		}
		raw = append(raw, b)
	}
	appendUTF16Unit := func(unit uint16) {
		if unit >= 0xD800 && unit <= 0xDBFF {
			flushRaw()
			if hasPendingHigh {
				flushPendingHigh()
			}
			flushRaw()
			pendingHigh = unit
			hasPendingHigh = true
			return
		}
		if unit >= 0xDC00 && unit <= 0xDFFF {
			flushRaw()
			if hasPendingHigh {
				high := pendingHigh
				hasPendingHigh = false
				r := rune(0x10000 + (int32(high)-0xD800)<<10 + (int32(unit) - 0xDC00))
				piece := styled()
				piece.text = string(r)
				pieces = append(pieces, piece)
			} else {
				piece := styled()
				piece.text = "\uFFFD"
				pieces = append(pieces, piece)
			}
			return
		}
		flushPendingHigh()
		flushRaw()
		piece := styled()
		piece.text = string(rune(unit))
		pieces = append(pieces, piece)
	}

	for i := 0; i < len(rtf); {
		c := rtf[i]
		if skipDepth >= 0 {
			switch c {
			case '{':
				depth++
				i++
			case '}':
				if depth == skipDepth {
					skipDepth = -1
					flushPendingHigh()
					flushRaw()
					if len(stack) > 0 {
						state = stack[len(stack)-1]
						stack = stack[:len(stack)-1]
					}
				}
				depth--
				i++
			case '\\':
				if i+1 < len(rtf) {
					if rtf[i+1] == '\'' && i+3 < len(rtf) {
						i += 4
					} else {
						i += 2
					}
				} else {
					i++
				}
			default:
				i++
			}
			continue
		}
		switch c {
		case '{':
			depth++
			stack = append(stack, state)
			i++
		case '}':
			flushPendingHigh()
			flushRaw()
			if len(stack) > 0 {
				state = stack[len(stack)-1]
				stack = stack[:len(stack)-1]
			}
			depth--
			i++
		case '\r', '\n':
			i++
		case '\\':
			if i+1 >= len(rtf) {
				i++
				continue
			}
			next := rtf[i+1]
			switch next {
			case '\\', '{', '}':
				appendRaw(next)
				i += 2
				continue
			case '\'':
				if i+3 < len(rtf) {
					if v, err := strconv.ParseUint(rtf[i+2:i+4], 16, 8); err == nil {
						appendRaw(byte(v))
						i += 4
						continue
					}
				}
				i += 2
				continue
			case '*':
				if depth > 0 {
					skipDepth = depth
				}
				i += 2
				continue
			case '~':
				appendRaw(' ')
				i += 2
				continue
			case '-', '_':
				i += 2
				continue
			case 'u':
				j := i + 2
				sign := 1
				if j < len(rtf) && rtf[j] == '-' {
					sign = -1
					j++
				}
				k := j
				value := 0
				for k < len(rtf) && rtf[k] >= '0' && rtf[k] <= '9' {
					value = value*10 + int(rtf[k]-'0')
					k++
				}
				if k == j {
					i += 2
					continue
				}
				appendUTF16Unit(uint16((sign * value) & 0xFFFF))
				i = k
				if i < len(rtf) && rtf[i] == ' ' {
					i++
				}
				remaining := state.uc
				if remaining < 0 {
					remaining = 1
				}
				for remaining > 0 && i < len(rtf) {
					if rtf[i] == '\\' {
						if i+3 < len(rtf) && rtf[i+1] == '\'' {
							i += 4
							remaining--
							continue
						}
						break
					}
					if rtf[i] == '{' || rtf[i] == '}' {
						break
					}
					i++
					remaining--
				}
				continue
			}
			if !isRTFAlpha(next) {
				i += 2
				continue
			}
			j := i + 1
			for j < len(rtf) && isRTFAlpha(rtf[j]) {
				j++
			}
			word := rtf[i+1 : j]
			k := j
			sign := 1
			if k < len(rtf) && rtf[k] == '-' {
				sign = -1
				k++
			}
			digitStart := k
			param := 0
			for k < len(rtf) && rtf[k] >= '0' && rtf[k] <= '9' {
				param = param*10 + int(rtf[k]-'0')
				k++
			}
			hasParam := k > digitStart
			if hasParam {
				param *= sign
			}
			if k < len(rtf) && rtf[k] == ' ' {
				k++
			}
			i = k
			switch word {
			case "fonttbl", "colortbl", "expandedcolortbl", "stylesheet", "info", "pict", "object", "header", "footer", "footnote", "fldinst", "listtable", "listoverridetable", "revtbl", "rsidtbl", "generator", "latentstyles", "datastore", "themedata", "colorschememapping":
				if depth > 0 {
					skipDepth = depth
				}
			case "par", "line":
				flushPendingHigh()
				appendText("\n")
			case "tab":
				flushPendingHigh()
				appendText("\t")
			case "f":
				if hasParam && param != state.font {
					flushPendingHigh()
					flushRaw()
					state.font = param
				}
			case "fs":
				if hasParam && param > 0 && (!state.hasFontSize || state.fontSizeHalf != param) {
					flushPendingHigh()
					flushRaw()
					state.fontSizeHalf = param
					state.hasFontSize = true
				}
			case "cf":
				if hasParam && param >= 0 && (!state.hasColor || state.colorIndex != param) {
					flushPendingHigh()
					flushRaw()
					state.colorIndex = param
					state.hasColor = true
				}
			case "ql", "qc", "qr", "qj":
				target := "left"
				if word == "qc" {
					target = "center"
				} else if word == "qr" {
					target = "right"
				}
				if state.align != target {
					flushPendingHigh()
					flushRaw()
					state.align = target
				}
			case "pard":
				if state.align != "" {
					flushPendingHigh()
					flushRaw()
					state.align = ""
				}
			case "uc":
				if hasParam && param >= 0 {
					state.uc = param
				}
			}
		default:
			appendRaw(c)
			i++
		}
	}
	flushPendingHigh()
	flushRaw()
	return pieces
}

func latin1RTFString(b []byte) string {
	runes := make([]rune, len(b))
	for i, c := range b {
		runes[i] = rune(c)
	}
	return string(runes)
}

func decodeRTFEncoding(enc encoding.Encoding, raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if enc == nil {
		return latin1RTFString(raw)
	}
	if enc == xunicode.UTF8 {
		raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	}
	out, err := enc.NewDecoder().Bytes(raw)
	if err != nil {
		return latin1RTFString(raw)
	}
	return string(out)
}

func scoreRTFText(s string) (score float64, replacements, controls int) {
	runes := []rune(s)
	if len(runes) == 0 {
		return 0, 0, 0
	}
	total := 0.0
	for _, r := range runes {
		switch {
		case r == utf8.RuneError:
			replacements++
			total -= 12
		case r == '\n' || r == '\r' || r == '\t':
			total += 0.5
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			controls++
			total -= 8
		case unicode.Is(unicode.Hiragana, r):
			total += 6
		case unicode.Is(unicode.Katakana, r):
			total += 4
		case unicode.Is(unicode.Han, r):
			total += 2
		case r >= 0x3000 && r <= 0x303f:
			total += 3
		case r >= 0xff01 && r <= 0xff5e:
			total += 2
		case unicode.IsLetter(r) && (unicode.Is(unicode.Latin, r) || unicode.Is(unicode.Greek, r) || unicode.Is(unicode.Cyrillic, r)):
			total += 2
		case r >= 0x20 && r <= 0x7e:
			total += 1
		case unicode.IsSpace(r):
			total += 1
		}
	}
	return total / float64(len(runes)), replacements, controls
}

func detectRTFEncoding(raw []byte) (encoding.Encoding, bool) {
	if len(raw) == 0 {
		return xunicode.UTF8, true
	}
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		return xunicode.UTF8, true
	}
	asciiOnly := true
	for _, b := range raw {
		if b >= 0x80 {
			asciiOnly = false
			break
		}
	}
	if asciiOnly {
		return xunicode.UTF8, true
	}
	if utf8.Valid(raw) {
		return xunicode.UTF8, true
	}

	type scoredCandidate struct {
		candidate rtfFallbackCandidate
		score     float64
		repl      int
		controls  int
		valid     bool
	}
	var best, second scoredCandidate
	for idx, candidate := range rtfFallbackCandidates[1:] {
		out, err := candidate.enc.NewDecoder().Bytes(raw)
		score, repl, controls := scoreRTFText(string(out))
		valid := err == nil
		if !valid {
			score -= 5
		}
		current := scoredCandidate{candidate: candidate, score: score, repl: repl, controls: controls, valid: valid}
		if idx == 0 || current.score > best.score {
			second = best
			best = current
		} else if idx == 1 || current.score > second.score {
			second = current
		}
	}
	if !best.valid || best.repl > 0 || best.controls > 0 || best.score < 0.5 {
		return nil, false
	}
	if second.candidate.enc != nil && best.score-second.score < 0.35 {
		return nil, false
	}
	return best.candidate.enc, true
}

type rtfStyleInfo struct {
	FontSizeHalf int
	HasFontSize  bool
	Color        [4]float64
	Align        string
	FontFamily   string
}

func sameRTFStyle(a, b rtfTextPiece) bool {
	return a.font == b.font &&
		a.hasFontSize == b.hasFontSize && a.fontSizeHalf == b.fontSizeHalf &&
		a.hasColor == b.hasColor && a.colorIndex == b.colorIndex &&
		a.align == b.align
}

func decodeRTFText(rtf string) (string, rtfStyleInfo) {
	style := rtfStyleInfo{
		Color:      [4]float64{0, 0, 0, 1},
		Align:      "left",
		FontFamily: "sans",
	}
	if !strings.Contains(rtf, `\rtf`) {
		if idx := strings.Index(rtf, "{\\rtf"); idx >= 0 {
			rtf = rtf[idx:]
		} else {
			return strings.TrimSpace(textsanitize.String(rtf)), style
		}
	}
	fonts := parseRTFFonts(rtf)
	colors := parseRTFColorTable(rtf)
	pieces := parseRTFPieces(rtf)
	merged := make([]rtfTextPiece, 0, len(pieces))
	for _, piece := range pieces {
		if len(piece.raw) > 0 && len(merged) > 0 && len(merged[len(merged)-1].raw) > 0 && sameRTFStyle(merged[len(merged)-1], piece) {
			merged[len(merged)-1].raw = append(merged[len(merged)-1].raw, piece.raw...)
			continue
		}
		merged = append(merged, piece)
	}
	pieces = merged
	rawByFont := make(map[int][]byte)
	for _, piece := range pieces {
		if len(piece.raw) > 0 {
			rawByFont[piece.font] = append(rawByFont[piece.font], piece.raw...)
		}
	}
	encByFont := make(map[int]encoding.Encoding)
	preserveBytes := make(map[int]bool)
	for font, raw := range rawByFont {
		if def, ok := fonts[font]; ok && def.HasCharset {
			if enc, ok := rtfCharsetEncoding(def.Charset); ok {
				encByFont[font] = enc
				continue
			}
		}
		enc, confident := detectRTFEncoding(raw)
		if !confident {
			log.Printf("importer: low-confidence RTF charset for font %d (%d bytes); preserving raw bytes", font, len(raw))
			preserveBytes[font] = true
			continue
		}
		encByFont[font] = enc
	}
	// A GoodNotes text element has a single style while RTF can contain
	// multiple runs. Pick the style with the most visible non-space runes;
	// ties keep the earliest run. This keeps the main body style and falls
	// back to the leading run for short or mixed boxes.
	type styleAccum struct {
		key    string
		style  rtfStyleInfo
		weight int
		order  int
	}
	var accum []styleAccum
	byKey := make(map[string]int)
	var b strings.Builder
	for _, piece := range pieces {
		var decoded string
		if len(piece.raw) == 0 {
			decoded = piece.text
		} else {
			enc := encByFont[piece.font]
			if preserveBytes[piece.font] {
				enc = nil
			}
			decoded = decodeRTFEncoding(enc, piece.raw)
		}
		b.WriteString(decoded)
		weight := 0
		for _, r := range decoded {
			if !unicode.IsSpace(r) {
				weight++
			}
		}
		if weight == 0 {
			continue
		}
		pieceAlign := piece.align
		if pieceAlign != "center" && pieceAlign != "right" {
			pieceAlign = "left"
		}
		pieceColor := [4]float64{0, 0, 0, 1}
		if piece.hasColor {
			pieceColor = resolveRTFColor(colors, piece.colorIndex)
		}
		fontName := ""
		fontFamily := "sans"
		if def, ok := fonts[piece.font]; ok {
			fontName = def.Name
			fontFamily = rtfFontFamily(fontName)
		}
		key := strconv.Itoa(piece.fontSizeHalf) + "|" +
			strconv.FormatBool(piece.hasFontSize) + "|" +
			strconv.Itoa(piece.colorIndex) + "|" +
			strconv.FormatBool(piece.hasColor) + "|" +
			pieceAlign + "|" + strconv.Itoa(piece.font) + "|" + fontFamily
		idx, ok := byKey[key]
		if !ok {
			idx = len(accum)
			byKey[key] = idx
			accum = append(accum, styleAccum{
				key: key,
				style: rtfStyleInfo{
					FontSizeHalf: piece.fontSizeHalf,
					HasFontSize:  piece.hasFontSize,
					Color:        pieceColor,
					Align:        pieceAlign,
					FontFamily:   fontFamily,
				},
				order: idx,
			})
		}
		accum[idx].weight += weight
	}
	if len(accum) > 0 {
		best := accum[0]
		for _, candidate := range accum[1:] {
			if candidate.weight > best.weight || (candidate.weight == best.weight && candidate.order < best.order) {
				best = candidate
			}
		}
		style = best.style
	}
	txt := strings.TrimSpace(b.String())
	return textsanitize.String(txt), style
}
