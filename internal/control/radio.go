package control

import (
	"encoding/json"
	"flag"
	"io"
	"net/url"
	"strconv"
	"strings"
)

type FacetParams struct {
	Prefix string `json:"prefix,omitempty"`
	Source string `json:"source,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

type CustomStationParams struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Homepage string `json:"homepage,omitempty"`
}

// Local streams may use a LAN host or a private server.
func validStreamURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0
	}
	return true
}

func DecodeRadioRequest(method string, raw json.RawMessage) (any, error) {
	switch method {
	case "catalog.status", "catalog.sync", "history.clear":
		return struct{}{}, DecodeParams(raw, &struct{}{})
	case "stations.get", "stations.custom.remove", "history.remove":
		var p FavoriteMutationParams
		if err := DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		p.StationUUID = strings.TrimSpace(p.StationUUID)
		if p.StationUUID == "" {
			return nil, invalidArgument("stationUuid required")
		}
		return p, nil
	case "stations.custom.add":
		var p CustomStationParams
		if err := DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		p.Name, p.URL, p.Homepage = strings.TrimSpace(p.Name), strings.TrimSpace(p.URL), strings.TrimSpace(p.Homepage)
		if p.Name == "" || !validStreamURL(p.URL) || p.Homepage != "" && !validStreamURL(p.Homepage) {
			return nil, invalidArgument("expected name, HTTP(S) stream URL and optional HTTP(S) homepage")
		}
		return p, nil
	case "stations.countries", "stations.languages", "stations.tags":
		p := FacetParams{Limit: 50}
		if err := DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		switch p.Source {
		case "", "all", "favorites", "history", "custom":
		default:
			return nil, invalidArgument("invalid station source")
		}
		if p.Limit < 1 || p.Limit > 200 || p.Offset < 0 {
			return nil, invalidArgument("expected limit 1..200 and nonnegative offset")
		}
		return p, nil
	}
	return nil, invalidArgument("unknown radio command")
}

// Allow flags on either side of positional arguments. Check presence, not
// values, so a second occurrence cannot hide an explicit false or zero.
func uniqueFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	seen := map[string]bool{}
	var pos []string
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			return append(pos, args...), nil
		}
		if !strings.HasPrefix(arg, "--") {
			pos = append(pos, arg)
			continue
		}
		name, value, assigned := strings.Cut(arg[2:], "=")
		f := fs.Lookup(name)
		if f == nil || seen[name] {
			return nil, invalidArgument("unknown or duplicate flag --" + name)
		}
		seen[name] = true
		if !assigned {
			if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
				value = "true"
			} else if len(args) > 0 && !strings.HasPrefix(args[0], "--") {
				value, args = args[0], args[1:]
			} else {
				return nil, invalidArgument("missing value for --" + name)
			}
		}
		if fs.Set(name, value) != nil {
			return nil, invalidArgument("invalid --" + name)
		}
	}
	return pos, nil
}

func parseRadioArgs(args []string) (string, any, error) {
	method := args[0] + "." + args[1]
	args = args[2:]
	if method == "stations.custom" && len(args) > 0 {
		method += "." + args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	var custom CustomStationParams
	var facet FacetParams
	switch method {
	case "stations.custom.add":
		fs.StringVar(&custom.Homepage, "homepage", "", "")
	case "stations.countries", "stations.languages", "stations.tags":
		fs.StringVar(&facet.Source, "source", "", "")
		fs.StringVar(&facet.Prefix, "prefix", "", "")
		fs.IntVar(&facet.Limit, "limit", 50, "")
		fs.IntVar(&facet.Offset, "offset", 0, "")
	}
	pos, err := uniqueFlags(fs, args)
	if err != nil {
		return "", nil, err
	}
	bad := invalidArgument("invalid radio command or arguments (see ctl --help)")
	var p any
	switch method {
	case "catalog.status", "catalog.sync", "history.clear":
		if len(pos) != 0 {
			return "", nil, bad
		}
		return method, nil, nil
	case "stations.get", "stations.custom.remove", "history.remove":
		if len(pos) != 1 {
			return "", nil, bad
		}
		p = FavoriteMutationParams{StationUUID: pos[0]}
	case "stations.custom.add":
		if len(pos) != 2 {
			return "", nil, bad
		}
		custom.Name, custom.URL = pos[0], pos[1]
		p = custom
	case "stations.countries", "stations.languages", "stations.tags":
		if len(pos) != 0 || facet.Limit == 0 {
			return "", nil, bad
		}
		p = facet
	default:
		return "", nil, bad
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", nil, bad
	}
	params, err := DecodeRadioRequest(method, raw)
	return method, params, err
}
