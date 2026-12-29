package jobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	pcmodel "github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/nananek/nekono-library/server/internal/model"
	"github.com/nananek/nekono-library/server/internal/storage"
)

func init() {
	pcmodel.ConfigPath = "disable"
}

type imagePage struct {
	Data     []byte
	WidthPt  float64
	HeightPt float64
}

// buildImagePDF creates a simple image-only PDF with one image per page.
func buildImagePDF(pages []imagePage) ([]byte, error) {
	if len(pages) == 0 {
		return nil, errors.New("no pages")
	}
	type obj struct {
		num  int
		body []byte
	}
	var objs []obj
	next := 3
	type pageObj struct {
		pageNum, contentNum, imageNum int
		content                       []byte
		width, height                 float64
	}
	var po []pageObj
	for _, p := range pages {
		if p.WidthPt <= 0 {
			p.WidthPt = 595
		}
		if p.HeightPt <= 0 {
			p.HeightPt = 842
		}
		data, format, err := decodeImageForPDF(p.Data)
		if err != nil {
			return nil, err
		}
		cfg, f, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		if f != "jpeg" {
			return nil, fmt.Errorf("unexpected image format %s", format)
		}
		pageNum := next
		contentNum := next + 1
		imageNum := next + 2
		next += 3
		content := []byte(fmt.Sprintf("q %.4f 0 0 %.4f 0 0 cm /Im0 Do Q\n", p.WidthPt, p.HeightPt))
		po = append(po, pageObj{pageNum: pageNum, contentNum: contentNum, imageNum: imageNum, content: content, width: p.WidthPt, height: p.HeightPt})
		imgHeader := fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n", cfg.Width, cfg.Height, len(data))
		objs = append(objs,
			obj{contentNum, append([]byte(fmt.Sprintf("<< /Length %d >>\nstream\n", len(content))), append(content, []byte("endstream")...)...)},
			obj{imageNum, append(append([]byte(imgHeader), data...), []byte("\nendstream")...)},
		)
		_ = pageNum
	}
	var kids []string
	for _, p := range po {
		kids = append(kids, fmt.Sprintf("%d 0 R", p.pageNum))
		body := fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.4f %.4f] /Resources << /XObject << /Im0 %d 0 R >> >> /Contents %d 0 R >>",
			p.width, p.height, p.imageNum, p.contentNum)
		objs = append(objs, obj{p.pageNum, []byte(body)})
	}
	objs = append(objs,
		obj{1, []byte("<< /Type /Catalog /Pages 2 0 R >>")},
		obj{2, []byte(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(po)))},
	)
	// Sort objects by number and write.
	byNum := make(map[int][]byte, len(objs))
	for _, o := range objs {
		byNum[o.num] = o.body
	}
	maxNum := 0
	for n := range byNum {
		if n > maxNum {
			maxNum = n
		}
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, maxNum+1)
	for n := 1; n <= maxNum; n++ {
		body, ok := byNum[n]
		if !ok {
			return nil, fmt.Errorf("missing pdf object %d", n)
		}
		offsets[n] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n", n)
		b.Write(body)
		b.WriteString("\nendobj\n")
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", maxNum+1)
	for n := 1; n <= maxNum; n++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[n])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", maxNum+1, xref)
	return b.Bytes(), nil
}

func decodeImageForPDF(data []byte) ([]byte, string, error) {
	ct := detectImageType(data)
	if ct == "image/jpeg" {
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || format != "jpeg" || cfg.Width <= 0 || cfg.Height <= 0 {
			return nil, "", errors.New("invalid jpeg")
		}
		return data, "jpeg", nil
	}
	if ct == "image/png" {
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, "", err
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "png", nil
	}
	return nil, "", errors.New("unsupported image format")
}

func detectImageType(data []byte) string {
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}
	if len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n" {
		return "image/png"
	}
	return ""
}

type exportRunner struct {
	blobs    storage.BlobStore
	cacheDir string
}

func (r *exportRunner) run(ctx context.Context, jobID string, bookID string, sourceKind string, pages []pageForExport, outlines []model.OutlineNode) (string, error) {
	if err := os.MkdirAll(filepath.Join(r.cacheDir, "exports"), 0o755); err != nil {
		return "", err
	}
	pages = append([]pageForExport(nil), pages...)
	sort.SliceStable(pages, func(i, j int) bool { return pages[i].Idx < pages[j].Idx })
	if len(pages) == 0 {
		return "", errors.New("book has no pages")
	}
	var out []byte
	switch sourceKind {
	case "pdf":
		key, _ := bgInfo(pages[0].BgRef)
		if key == "" {
			return "", errors.New("book has no background PDF")
		}
		data, err := r.readBlob(ctx, key)
		if err != nil {
			return "", err
		}
		out = data
	case "images":
		ip := make([]imagePage, 0, len(pages))
		for _, p := range pages {
			key, _ := bgInfo(p.BgRef)
			if key == "" {
				return "", fmt.Errorf("page %d has no image", p.Idx)
			}
			data, err := r.readBlob(ctx, key)
			if err != nil {
				return "", fmt.Errorf("page %d image: %w", p.Idx, err)
			}
			ip = append(ip, imagePage{Data: data, WidthPt: p.WidthPt, HeightPt: p.HeightPt})
		}
		var err error
		out, err = buildImagePDF(ip)
		if err != nil {
			return "", err
		}
	case "goodnotes":
		sources := map[string]*pcmodel.Context{}
		pageCache := map[string][]byte{}
		loadSource := func(key string) (*pcmodel.Context, error) {
			if c, ok := sources[key]; ok {
				return c, nil
			}
			data, err := r.readBlob(ctx, key)
			if err != nil {
				return nil, err
			}
			srcCtx, err := api.ReadAndValidate(ctx, bytes.NewReader(data), pcmodel.NewDefaultConfiguration())
			if err != nil {
				return nil, fmt.Errorf("read background pdf %s: %w", key, err)
			}
			sources[key] = srcCtx
			return srcCtx, nil
		}
		extractPDFPage := func(key string, pageIdx int) ([]byte, error) {
			cacheKey := fmt.Sprintf("%s#%d", key, pageIdx)
			if b, ok := pageCache[cacheKey]; ok {
				return b, nil
			}
			srcCtx, err := loadSource(key)
			if err != nil {
				return nil, err
			}
			if pageIdx < 0 {
				return nil, fmt.Errorf("invalid background page %d", pageIdx)
			}
			pageCtx, err := pdfcpu.ExtractPages(ctx, srcCtx, []int{pageIdx + 1}, false)
			if err != nil {
				return nil, fmt.Errorf("extract %s page %d: %w", key, pageIdx, err)
			}
			var buf bytes.Buffer
			if err := api.WriteContext(ctx, pageCtx, &buf); err != nil {
				return nil, fmt.Errorf("write extracted page: %w", err)
			}
			pageCache[cacheKey] = buf.Bytes()
			return buf.Bytes(), nil
		}
		streams := make([][]byte, 0, len(pages))
		for _, p := range pages {
			kind, pageIdx := bgKind(p.BgRef)
			key, _ := bgInfo(p.BgRef)
			if key == "" {
				return "", fmt.Errorf("page %d has no background reference", p.Idx)
			}
			switch kind {
			case "pdf":
				b, err := extractPDFPage(key, pageIdx)
				if err != nil {
					return "", err
				}
				streams = append(streams, b)
			case "image":
				data, err := r.readBlob(ctx, key)
				if err != nil {
					return "", fmt.Errorf("page %d image: %w", p.Idx, err)
				}
				b, err := buildImagePDF([]imagePage{{Data: data, WidthPt: p.WidthPt, HeightPt: p.HeightPt}})
				if err != nil {
					return "", fmt.Errorf("page %d image pdf: %w", p.Idx, err)
				}
				streams = append(streams, b)
			default:
				return "", fmt.Errorf("page %d has unsupported background kind %q", p.Idx, kind)
			}
		}
		if len(streams) == 1 {
			out = streams[0]
		} else {
			rs := make([]io.ReadSeeker, 0, len(streams))
			for _, st := range streams {
				rs = append(rs, bytes.NewReader(st))
			}
			var merged bytes.Buffer
			if err := api.MergeRaw(ctx, rs, &merged, false, pcmodel.NewDefaultConfiguration()); err != nil {
				return "", fmt.Errorf("merge pdf: %w", err)
			}
			out = merged.Bytes()
		}
	default:
		return "", fmt.Errorf("unsupported source kind %q", sourceKind)
	}
	out, err := applyOutlines(ctx, out, outlines, len(pages))
	if err != nil {
		return "", fmt.Errorf("write outlines: %w", err)
	}
	key := storage.ExportKey(jobID)
	if err := r.blobs.Put(ctx, key, bytes.NewReader(out), int64(len(out)), "application/pdf"); err != nil {
		return "", err
	}
	return key, nil
}

func (r *exportRunner) readBlob(ctx context.Context, key string) ([]byte, error) {
	rc, err := r.blobs.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func buildBookmarks(nodes []model.OutlineNode, pageCount int) []pdfcpu.Bookmark {
	if pageCount <= 0 {
		return nil
	}
	var out []pdfcpu.Bookmark
	for _, n := range nodes {
		page := n.PageIdx
		if page < 0 {
			page = 0
		}
		if page >= pageCount {
			page = pageCount - 1
		}
		title := n.Title
		if strings.TrimSpace(title) == "" {
			title = "Untitled"
		}
		bm := pdfcpu.Bookmark{Title: title, PageFrom: page + 1}
		if len(n.Children) > 0 {
			bm.Kids = buildBookmarks(n.Children, pageCount)
		}
		out = append(out, bm)
	}
	return out
}

func applyOutlines(ctx context.Context, data []byte, outlines []model.OutlineNode, pageCount int) ([]byte, error) {
	if pageCount <= 0 {
		return nil, errors.New("no pages")
	}
	pdfCtx, err := api.ReadAndValidate(ctx, bytes.NewReader(data), pcmodel.NewDefaultConfiguration())
	if err != nil {
		return nil, err
	}
	bms := buildBookmarks(outlines, pageCount)
	if len(bms) > 0 {
		if err := pdfcpu.AddBookmarks(ctx, pdfCtx, bms, true); err != nil {
			return nil, err
		}
	} else {
		if _, err := pdfcpu.RemoveBookmarks(ctx, pdfCtx); err != nil && !errors.Is(err, pdfcpu.ErrNoBookmarks) {
			return nil, err
		}
	}
	var buf bytes.Buffer
	if err := api.WriteContext(ctx, pdfCtx, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type pageForExport struct {
	Idx      int
	WidthPt  float64
	HeightPt float64
	BgRef    map[string]any
}

func bgInfo(ref map[string]any) (string, int) {
	if ref == nil {
		return "", 0
	}
	key, _ := ref["object_key"].(string)
	page := 0
	if f, ok := ref["page"].(float64); ok {
		page = int(f)
	}
	return key, page
}

func bgKind(ref map[string]any) (string, int) {
	if ref == nil {
		return "", 0
	}
	k, _ := ref["kind"].(string)
	page := 0
	if f, ok := ref["page"].(float64); ok {
		page = int(f)
	}
	return k, page
}
