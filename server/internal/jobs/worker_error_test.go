package jobs

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nananek/nekono-library/server/internal/importer"
)

func TestPublicJobErrorHidesInternalDetails(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "invalid archive", err: fmt.Errorf("parse goodnotes: %w: bad zip", importer.ErrInvalidArchive), want: "invalid book file"},
		{name: "invalid book", err: importer.ErrInvalidBook, want: "invalid book file"},
		{name: "legacy pdf", err: errors.New("legacy_pdf_background: old"), want: "legacy_pdf_background: 旧形式の本です。削除して取り込み直してください"},
		{name: "missing font", err: errors.New("font_missing: serif"), want: "font_missing: テキスト注釈に必要なフォントが見つかりません"},
		{name: "internal", err: errors.New("pq: password authentication failed for user library"), want: "internal error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := publicJobError(tc.err); got != tc.want {
				t.Fatalf("publicJobError=%q want %q", got, tc.want)
			}
		})
	}
}
