package control

import (
	"flag"
	"io"
	"strings"
)

func parseBookmarkCommand(args []string) (string, any, error) {
	bad := invalidArgument("invalid bookmark command or arguments (see ctl --help)")
	if len(args) < 3 || strings.TrimSpace(args[2]) == "" || strings.HasPrefix(args[2], "-") {
		return "", nil, bad
	}
	method := "bookmarks." + args[1]
	id := args[2]
	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var req BookmarkRequest
	var limit int
	var note *string
	setNote := func(raw string) error {
		if note != nil {
			return bad
		}
		note = &raw
		return nil
	}
	switch method {
	case "bookmarks.list":
		p := &BookmarkListParams{EpisodeID: id}
		fs.IntVar(&limit, "limit", 0, "")
		fs.IntVar(&p.Offset, "offset", 0, "")
		req = p
	case "bookmarks.add":
		p := &BookmarkAddParams{EpisodeID: id}
		fs.Func("at", "", func(raw string) error {
			if p.PositionMs != nil {
				return bad
			}
			at, err := ParsePositionMs(raw)
			p.PositionMs = &at
			return err
		})
		fs.Func("note", "", setNote)
		fs.BoolVar(&p.AllowDuplicate, "allow-duplicate", false, "")
		req = p
	case "bookmarks.edit":
		req = &BookmarkEditParams{BookmarkID: id}
		fs.Func("note", "", setNote)
	case "bookmarks.delete":
		req = &BookmarkDeleteParams{BookmarkID: id}
	default:
		return "", nil, bad
	}
	if err := fs.Parse(args[3:]); err != nil || fs.NArg() != 0 {
		return "", nil, bad
	}
	switch p := req.(type) {
	case *BookmarkListParams:
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "limit" {
				p.Limit = &limit
			}
		})
	case *BookmarkAddParams:
		if note != nil {
			p.Note = *note
		}
	case *BookmarkEditParams:
		p.Note = note
	}
	return method, req, req.Validate()
}
