package pdf

import (
	"strings"

	ledpdf "github.com/ledongthuc/pdf"
)

// The content walker mirrors ledongthuc/pdf's Page.Content text handling, but
// decodes each raw PDF string before splitting it into runes. Page.Content
// ranges over decoded strings directly, which turns raw UTF-16BE CJK bytes
// into U+FFFD before callers can identify the encoding.

type pdfMatrix [3][3]float64

var pdfIdentity = pdfMatrix{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}

func (x pdfMatrix) mul(y pdfMatrix) pdfMatrix {
	var z pdfMatrix
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			for k := 0; k < 3; k++ {
				z[i][j] += x[i][k] * y[k][j]
			}
		}
	}
	return z
}

type pdfStringEncoding uint8

const (
	pdfStringAuto pdfStringEncoding = iota
	pdfStringUTF16BE
	pdfStringUTF16LE
)

// Predefined CJK CMaps such as UniJIS-UTF16-H store text as big-endian
// UTF-16; ledongthuc/pdf returns those strings raw instead of decoding them.
func detectPDFStringEncoding(f ledpdf.Font) pdfStringEncoding {
	enc := f.V.Key("Encoding")
	name := enc.Name()
	if name == "" && enc.Kind() == ledpdf.Dict {
		name = enc.Key("BaseEncoding").Name()
	}
	normalized := strings.ToUpper(strings.NewReplacer("-", "", "_", "").Replace(name))
	switch {
	case strings.Contains(normalized, "UTF16LE") || strings.Contains(normalized, "UCS2LE"):
		return pdfStringUTF16LE
	case strings.Contains(normalized, "UTF16") || strings.Contains(normalized, "UCS2"):
		return pdfStringUTF16BE
	default:
		return pdfStringAuto
	}
}

type textGState struct {
	Tc     float64
	Tw     float64
	Th     float64
	Tl     float64
	Tf     ledpdf.Font
	Tfs    float64
	Tmode  int
	Trise  float64
	Tm     pdfMatrix
	Tlm    pdfMatrix
	CTM    pdfMatrix
	strEnc pdfStringEncoding
}

func popArgs(stk *ledpdf.Stack) []ledpdf.Value {
	n := stk.Len()
	args := make([]ledpdf.Value, n)
	for i := n - 1; i >= 0; i-- {
		args[i] = stk.Pop()
	}
	return args
}

func extractText(p ledpdf.Page) []ledpdf.Text {
	if p.V.IsNull() || p.V.Key("Contents").Kind() == ledpdf.Null {
		return nil
	}
	strm := p.V.Key("Contents")
	var enc ledpdf.TextEncoding

	g := textGState{Th: 1, CTM: pdfIdentity}
	var gstack []textGState
	var text []ledpdf.Text

	showText := func(s string, encoded bool) {
		decoded := s
		if encoded {
			switch g.strEnc {
			case pdfStringUTF16BE:
				decoded = decodeUTF16BEWithBOM(s)
			case pdfStringUTF16LE:
				decoded = decodeUTF16LEWithBOM(s)
			default:
				if enc != nil {
					decoded = enc.Decode(s)
				}
				decoded = decodePDFString(decoded)
			}
		} else {
			decoded = decodePDFString(decoded)
		}
		n := 0
		for _, ch := range decoded {
			var w0 float64
			if n < len(s) {
				w0 = g.Tf.Width(int(s[n]))
			}
			n++

			f := g.Tf.BaseFont()
			if i := strings.Index(f, "+"); i >= 0 {
				f = f[i+1:]
			}

			trm := pdfMatrix{{g.Tfs * g.Th, 0, 0}, {0, g.Tfs, 0}, {0, g.Trise, 1}}.mul(g.Tm).mul(g.CTM)
			text = append(text, ledpdf.Text{
				Font:     f,
				FontSize: trm[0][0],
				X:        trm[2][0],
				Y:        trm[2][1],
				W:        w0 / 1000 * trm[0][0],
				S:        string(ch),
			})

			tx := w0/1000*g.Tfs + g.Tc
			tx *= g.Th
			g.Tm = pdfMatrix{{1, 0, 0}, {0, 1, 0}, {tx, 0, 1}}.mul(g.Tm)
		}
	}

	ledpdf.Interpret(strm, func(stk *ledpdf.Stack, op string) {
		args := popArgs(stk)
		switch op {
		case "cm":
			if len(args) != 6 {
				panic("bad cm")
			}
			var m pdfMatrix
			for i := 0; i < 6; i++ {
				m[i/2][i%2] = args[i].Float64()
			}
			m[2][2] = 1
			g.CTM = m.mul(g.CTM)

		case "q":
			gstack = append(gstack, g)
		case "Q":
			n := len(gstack) - 1
			if n < 0 {
				break
			}
			g = gstack[n]
			gstack = gstack[:n]

		case "BT":
			g.Tm = pdfIdentity
			g.Tlm = g.Tm
		case "ET":

		case "T*":
			x := pdfMatrix{{1, 0, 0}, {0, 1, 0}, {0, -g.Tl, 1}}
			g.Tlm = x.mul(g.Tlm)
			g.Tm = g.Tlm

		case "Tc":
			if len(args) != 1 {
				panic("bad Tc")
			}
			g.Tc = args[0].Float64()
		case "Tw":
			if len(args) != 1 {
				panic("bad Tw")
			}
			g.Tw = args[0].Float64()
		case "Tz":
			if len(args) != 1 {
				panic("bad Tz")
			}
			g.Th = args[0].Float64() / 100
		case "TL":
			if len(args) != 1 {
				panic("bad TL")
			}
			g.Tl = args[0].Float64()
		case "Tr":
			if len(args) != 1 {
				panic("bad Tr")
			}
			g.Tmode = int(args[0].Int64())
		case "Ts":
			if len(args) != 1 {
				panic("bad Ts")
			}
			g.Trise = args[0].Float64()

		case "TD":
			if len(args) != 2 {
				panic("bad TD")
			}
			g.Tl = -args[1].Float64()
			fallthrough
		case "Td":
			if len(args) != 2 {
				panic("bad Td")
			}
			tx := args[0].Float64()
			ty := args[1].Float64()
			x := pdfMatrix{{1, 0, 0}, {0, 1, 0}, {tx, ty, 1}}
			g.Tlm = x.mul(g.Tlm)
			g.Tm = g.Tlm

		case "Tm":
			if len(args) != 6 {
				panic("bad Tm")
			}
			var m pdfMatrix
			for i := 0; i < 6; i++ {
				m[i/2][i%2] = args[i].Float64()
			}
			m[2][2] = 1
			g.Tm = m
			g.Tlm = m

		case "Tf":
			if len(args) != 2 {
				panic("bad Tf")
			}
			f := args[0].Name()
			g.Tf = p.Font(f)
			enc = g.Tf.Encoder()
			g.strEnc = detectPDFStringEncoding(g.Tf)
			g.Tfs = args[1].Float64()

		case "\"":
			if len(args) != 3 {
				panic("bad \"")
			}
			g.Tw = args[0].Float64()
			g.Tc = args[1].Float64()
			args = args[2:]
			fallthrough
		case "'":
			if len(args) != 1 {
				panic("bad '")
			}
			x := pdfMatrix{{1, 0, 0}, {0, 1, 0}, {0, -g.Tl, 1}}
			g.Tlm = x.mul(g.Tlm)
			g.Tm = g.Tlm
			fallthrough
		case "Tj":
			if len(args) != 1 {
				panic("bad Tj")
			}
			showText(args[0].RawString(), true)

		case "TJ":
			v := args[0]
			for i := 0; i < v.Len(); i++ {
				x := v.Index(i)
				if x.Kind() == ledpdf.String {
					showText(x.RawString(), true)
				} else {
					tx := -x.Float64() / 1000 * g.Tfs * g.Th
					g.Tm = pdfMatrix{{1, 0, 0}, {0, 1, 0}, {tx, 0, 1}}.mul(g.Tm)
				}
			}
			showText("\n", false)
		}
	})
	return text
}
