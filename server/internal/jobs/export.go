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
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/nananek/nekono-library/server/internal/storage"
)

func init() {
	model.ConfigPath = "disable"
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

func (r *exportRunner) run(ctx context.Context, jobID string, bookID string, sourceKind string, pages []pageForExport) (string, error) {
	if err := os.MkdirAll(filepath.Join(r.cacheDir, "exports"), 0o755); err != nil {
		return "", err
	}
	var out []byte
	switch sourceKind {
	case "pdf":
		if len(pages) == 0 {
			return "", errors.New("book has no pages")
		}
		key, page := bgInfo(pages[0].BgRef)
		if key == "" {
			return "", errors.New("book has no background PDF")
		}
		rc, err := r.blobs.Get(ctx, key)
		if err != nil {
			return "", err
		}
		defer rc.Close()
		out, err = io.ReadAll(rc)
		if err != nil {
			return "", err
		}
		_ = page
	case "images":
		ip := make([]imagePage, 0, len(pages))
		for _, p := range pages {
			key, _ := bgInfo(p.BgRef)
			rc, err := r.blobs.Get(ctx, key)
			if err != nil {
				return "", fmt.Errorf("page %d image: %w", p.Idx, err)
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return "", err
			}
			ip = append(ip, imagePage{Data: data, WidthPt: p.WidthPt, HeightPt: p.HeightPt})
		}
		var err error
		out, err = buildImagePDF(ip)
		if err != nil {
			return "", err
		}
	case "goodnotes":
		var streams [][]byte
		seenPDF := map[string]bool{}
		var imageBatch []imagePage
		flushImages := func() error {
			if len(imageBatch) == 0 {
				return nil
			}
			b, err := buildImagePDF(imageBatch)
			if err != nil {
				return err
			}
			streams = append(streams, b)
			imageBatch = nil
			return nil
		}
		for _, p := range pages {
			key, _ := bgInfo(p.BgRef)
			if key == "" {
				continue
			}
			if strings.HasPrefix(key, "assets/") {
				// Determine kind by probing Stat and reading; PDF backgrounds use bg kind.
			}
			kind, _ := bgKind(p.BgRef)
			rc, err := r.blobs.Get(ctx, key)
			if err != nil {
				return "", err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return "", err
			}
			if kind == "image" || (kind == "" && detectImageType(data) != "") {
				imageBatch = append(imageBatch, imagePage{Data: data, WidthPt: p.WidthPt, HeightPt: p.HeightPt})
				continue
			}
			if err := flushImages(); err != nil {
				return "", err
			}
			if !seenPDF[key] {
				seenPDF[key] = true
				streams = append(streams, data)
			}
		}
		if err := flushImages(); err != nil {
			return "", err
		}
		if len(streams) == 0 {
			return "", errors.New("book has no background pages")
		}
		if len(streams) == 1 {
			out = streams[0]
		} else {
			var rs []io.ReadSeeker
			for _, s := range streams {
				rs = append(rs, bytes.NewReader(s))
			}
			var merged bytes.Buffer
			if err := api.MergeRaw(ctx, rs, &merged, false, model.NewDefaultConfiguration()); err != nil {
				return "", fmt.Errorf("merge pdf: %w", err)
			}
			out = merged.Bytes()
		}
	default:
		return "", fmt.Errorf("unsupported source kind %q", sourceKind)
	}
	key := storage.ExportKey(jobID)
	if err := r.blobs.Put(ctx, key, bytes.NewReader(out), int64(len(out)), "application/pdf"); err != nil {
		return "", err
	}
	return key, nil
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
