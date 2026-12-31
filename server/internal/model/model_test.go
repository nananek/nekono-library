package model

import (
	"testing"
)

func ClampPageNumber(number PageNumber, pageCount int) PageNumber {
	if number < 1 {
		return 1
	}
	if pageCount > 0 && int(number) > pageCount {
		return PageNumber(pageCount)
	}
	return number
}

func ClampPageIndex(index PageIndex, pageCount int) PageIndex {
	return PageIndexFromNumber(ClampPageNumber(PageNumberFromIndex(index), pageCount))
}

func TestPageNumberConversions(t *testing.T) {
	cases := []struct {
		index  PageIndex
		number PageNumber
	}{
		{0, 1},
		{1, 2},
		{32, 33},
		{99, 100},
	}
	for _, tc := range cases {
		if got := PageNumberFromIndex(tc.index); got != tc.number {
			t.Errorf("PageNumberFromIndex(%d)=%d want %d", tc.index, got, tc.number)
		}
		if got := PageIndexFromNumber(tc.number); got != tc.index {
			t.Errorf("PageIndexFromNumber(%d)=%d want %d", tc.number, got, tc.index)
		}
		if got := PageIndexFromNumber(PageNumberFromIndex(tc.index)); got != tc.index {
			t.Errorf("roundtrip index %d -> %d", tc.index, got)
		}
	}
	if got := PageNumberFromIndex(-3); got != 1 {
		t.Errorf("negative index page=%d want 1", got)
	}
	if got := PageIndexFromNumber(0); got != 0 {
		t.Errorf("zero page index=%d want 0", got)
	}
	if got := PageIndexFromNumber(-2); got != 0 {
		t.Errorf("negative page index=%d want 0", got)
	}
}

func TestClampPageNumberAndIndex(t *testing.T) {
	if got := ClampPageNumber(0, 10); got != 1 {
		t.Errorf("ClampPageNumber(0,10)=%d want 1", got)
	}
	if got := ClampPageNumber(11, 10); got != 10 {
		t.Errorf("ClampPageNumber(11,10)=%d want 10", got)
	}
	if got := ClampPageNumber(5, 10); got != 5 {
		t.Errorf("ClampPageNumber(5,10)=%d want 5", got)
	}
	if got := ClampPageIndex(99, 10); got != 9 {
		t.Errorf("ClampPageIndex(99,10)=%d want 9", got)
	}
	if got := ClampPageIndex(-1, 10); got != 0 {
		t.Errorf("ClampPageIndex(-1,10)=%d want 0", got)
	}
}

func TestClampPageNumberAndIndexEdgeCases(t *testing.T) {
	if got := ClampPageNumber(-5, 10); got != 1 {
		t.Errorf("ClampPageNumber(-5,10)=%d want 1", got)
	}
	if got := ClampPageNumber(100, 0); got != 100 {
		t.Errorf("ClampPageNumber(100,0)=%d want 100", got)
	}
	if got := ClampPageIndex(-5, 10); got != 0 {
		t.Errorf("ClampPageIndex(-5,10)=%d want 0", got)
	}
	if got := ClampPageIndex(10, 0); got != 10 {
		t.Errorf("ClampPageIndex(10,0)=%d want 10", got)
	}
}

func TestViewerURLUsesPageNumber(t *testing.T) {
	if got := ViewerURL("book-1", PageNumberFromIndex(0)); got != "#/doc/book-1/1" {
		t.Errorf("ViewerURL first page=%q", got)
	}
	if got := ViewerURL("book-1", PageNumberFromIndex(32)); got != "#/doc/book-1/33" {
		t.Errorf("ViewerURL page 33=%q", got)
	}
	if got := ViewerURL("book-1", 0); got != "#/doc/book-1/1" {
		t.Errorf("ViewerURL zero page=%q", got)
	}
}

func TestPageNumberFromIndexSaturatesAtMaxInt(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	if got := PageNumberFromIndex(PageIndex(maxInt)); got <= 0 || got != PageNumber(maxInt) {
		t.Errorf("PageNumberFromIndex(MaxInt)=%d want %d (positive saturation)", got, maxInt)
	}
	if got := PageNumberFromIndex(PageIndex(maxInt - 1)); got != PageNumber(maxInt) {
		t.Errorf("PageNumberFromIndex(MaxInt-1)=%d want %d", got, maxInt)
	}
}

func TestPageIndexFromNumberForStorageBounds(t *testing.T) {
	cases := []struct {
		number PageNumber
		index  PageIndex
		ok     bool
	}{
		{0, 0, false},
		{-1, 0, false},
		{1, 0, true},
		{33, 32, true},
	}
	for _, tc := range cases {
		got, ok := PageIndexFromNumberForStorage(tc.number)
		if ok != tc.ok || (ok && got != tc.index) {
			t.Errorf("PageIndexFromNumberForStorage(%d)=(%d,%v) want (%d,%v)", tc.number, got, ok, tc.index, tc.ok)
		}
	}
	// The upper storage boundary (2^31) is only representable by PageNumber
	// on 64-bit platforms; keep the test compiling and meaningful on 386/arm.
	if int64(^uint(0)>>1) >= MaxStoredPageNumber {
		boundary := int64(1) << 31
		maxNumber := PageNumber(boundary)
		if got, ok := PageIndexFromNumberForStorage(maxNumber); !ok || got != PageIndex(MaxStoredPageIndex) {
			t.Errorf("PageIndexFromNumberForStorage(2^31)=(%d,%v) want (%d,true)", got, ok, MaxStoredPageIndex)
		}
		overflow := PageNumber(boundary + 1)
		if got, ok := PageIndexFromNumberForStorage(overflow); ok || got != 0 {
			t.Errorf("PageIndexFromNumberForStorage(2^31+1)=(%d,%v) want (0,false)", got, ok)
		}
	}
}
