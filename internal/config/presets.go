package config

import "strings"

// Preset is a list of channels the settings page offers to add in one go, so a new install has
// a good start. A preset's channels are added only where their URL is not in the
// settings yet; titles do not count, the owner may have renamed one.
type Preset struct {
	ID       string // the form value
	Name     string // the button: "Add <Name>"
	Channels []Channel
}

// Presets, in the order the page offers them. Each URL was live when it was added (the newest
// segment within seconds of the clock); broadcasters move their streams now and then.
var Presets = []Preset{{
	ID:   "de-public",
	Name: "German public TV (ARD, ZDF, arte, regional)",
	Channels: []Channel{
		{"Das Erste", "https://daserste-live.ard-mcdn.de/daserste/live/hls/de/master.m3u8"},
		{"ZDF", "https://zdf-hls-15.akamaized.net/hls/live/2016498/de/high/master.m3u8"},
		{"ZDFneo", "https://zdf-hls-16.akamaized.net/hls/live/2016499/de/high/master.m3u8"},
		{"ZDFinfo", "https://zdf-hls-17.akamaized.net/hls/live/2016500/de/high/master.m3u8"},
		{"3sat", "https://zdf-hls-18.akamaized.net/hls/live/2016501/dach/high/master.m3u8"},
		{"phoenix", "https://zdf-hls-19.akamaized.net/hls/live/2016502/de/high/master.m3u8"},
		{"arte", "https://artesimulcast.akamaized.net/hls/live/2030993/artelive_de/index.m3u8"},
		{"tagesschau24", "https://tagesschau-live.ard-mcdn.de/tagesschau/live/hls/de/master.m3u8"},
		{"BR", "https://mcdn.br.de/br/fs/bfs_sued/hls/de/master.m3u8"},
		{"HR", "https://hr-live.ard-mcdn.de/hr/live/hls/de/master.m3u8"},
		{"MDR", "https://mdr-live.ard-mcdn.de/mdr/live/hls/de/master.m3u8"},
		{"NDR", "https://mcdn.ndr.de/ndr/hls/ndr_fs/ndr_hh/master.m3u8"},
		{"RBB", "https://rbb-hls-berlin.akamaized.net/hls/live/2017824/rbb_berlin/index.m3u8"},
		{"WDR", "https://wdr-live.ard-mcdn.de/wdr/live/hls/de/master.m3u8"},
	},
}}

// PresetByID is the preset with that id.
func PresetByID(id string) (Preset, bool) {
	for _, p := range Presets {
		if p.ID == id {
			return p, true
		}
	}
	return Preset{}, false
}

// sameURL compares stream URLs as the page would mean them: spaces and the host's case aside.
func sameURL(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// Missing are the preset's channels whose URL is not among chs, in the preset's order.
func (p Preset) Missing(chs []Channel) []Channel {
	var out []Channel
	for _, c := range p.Channels {
		found := false
		for _, have := range chs {
			if sameURL(c.URL, have.URL) {
				found = true
				break
			}
		}
		if !found {
			out = append(out, c)
		}
	}
	return out
}
