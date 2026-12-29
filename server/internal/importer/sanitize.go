package importer

import "github.com/nananek/nekono-library/server/internal/textsanitize"

func sanitizeOutline(in []OutlineInput) {
	for i := range in {
		in[i].Title = textsanitize.String(in[i].Title)
		sanitizeOutline(in[i].Children)
	}
}

func sanitizeParsedBook(book *ParsedBook) *ParsedBook {
	if book == nil {
		return nil
	}
	book.Title = textsanitize.String(book.Title)
	book.Author = textsanitize.String(book.Author)
	book.Lang = textsanitize.String(book.Lang)
	book.Folder = textsanitize.String(book.Folder)
	book.CoverKey = textsanitize.String(book.CoverKey)
	if book.Meta != nil {
		if v, ok := textsanitize.Value(book.Meta).(map[string]any); ok {
			book.Meta = v
		} else {
			book.Meta = map[string]any{}
		}
	}
	for i := range book.Tags {
		book.Tags[i] = textsanitize.String(book.Tags[i])
	}
	for i := range book.Pages {
		book.Pages[i].Text = textsanitize.String(book.Pages[i].Text)
		book.Pages[i].BgRef = textsanitize.Value(book.Pages[i].BgRef)
	}
	sanitizeOutline(book.Outline)
	for i := range book.Elements {
		book.Elements[i].Data = textsanitize.Value(book.Elements[i].Data)
	}
	for i := range book.Warnings {
		book.Warnings[i] = textsanitize.String(book.Warnings[i])
	}
	return book
}
