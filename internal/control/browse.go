package control

import (
	"encoding/json"
	"flag"
	"strings"
)

type ChartParams struct {
	Country  string `json:"country,omitempty"`
	Category string `json:"category,omitempty"`
	Limit    int    `json:"limit"`
	Random   bool   `json:"random,omitempty"`
}
type ChannelParams struct {
	ArtistID string `json:"artistId"`
	Country  string `json:"country,omitempty"`
	Limit    int    `json:"limit"`
}
type DiscoverParams struct {
	URL string `json:"url"`
}

func DecodeBrowseParams(method string, raw json.RawMessage) (any, error) {
	var p any
	switch method {
	case "podcasts.categories":
		p = &struct{}{}
	case "podcasts.charts":
		p = &ChartParams{Limit: 25}
	case "podcasts.channel_shows":
		p = &ChannelParams{Limit: 50}
	case "podcasts.discover":
		p = &DiscoverParams{}
	default:
		return nil, invalidArgument("unknown discovery method")
	}
	if err := DecodeParams(raw, p); err != nil {
		return nil, err
	}
	return p, validateBrowse(p)
}

func validateBrowse(params any) error {
	var limit int
	switch p := params.(type) {
	case *DiscoverParams:
		p.URL = strings.TrimSpace(p.URL)
		if !validStreamURL(p.URL) {
			return invalidArgument("expected HTTP(S) page or feed URL")
		}
		return nil
	case *ChartParams:
		limit = p.Limit
	case *ChannelParams:
		p.ArtistID = strings.TrimSpace(p.ArtistID)
		if p.ArtistID == "" || strings.Trim(p.ArtistID, "0123456789") != "" {
			return invalidArgument("expected numeric artistId")
		}
		limit = p.Limit
	default:
		return nil
	}
	if limit < 1 || limit > 100 {
		return invalidArgument("expected limit 1..100")
	}
	return nil
}

func parseBrowseArgs(method string, args []string) (string, any, error) {
	method = strings.ReplaceAll(method, "-", "_")
	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	var chart ChartParams
	var channel ChannelParams
	var params any
	count := 0
	switch method {
	case "podcasts.charts":
		fs.StringVar(&chart.Country, "country", "", "")
		fs.StringVar(&chart.Category, "category", "", "")
		fs.IntVar(&chart.Limit, "limit", 25, "")
		fs.BoolVar(&chart.Random, "random", false, "")
		params = &chart
	case "podcasts.channel_shows":
		fs.StringVar(&channel.Country, "country", "", "")
		fs.IntVar(&channel.Limit, "limit", 50, "")
		count = 1
	case "podcasts.discover":
		count = 1
	}
	pos, err := uniqueFlags(fs, args)
	if err != nil {
		return "", nil, err
	}
	if len(pos) != count {
		return "", nil, invalidArgument("unexpected number of discovery arguments")
	}
	switch method {
	case "podcasts.channel_shows":
		channel.ArtistID = pos[0]
		params = &channel
	case "podcasts.discover":
		params = &DiscoverParams{URL: pos[0]}
	}
	return method, params, validateBrowse(params)
}
