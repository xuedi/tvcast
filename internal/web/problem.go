package web

// When the TV does not do what was asked: the cause named (tv.Problem), shown as a box with the
// steps and a link to Settings on the media page, the Live page, the remote page and the error
// page, and by its title in the now line. A play VLC never showed says why too, from what the
// relay saw of its stream (session.Unplayed).

import (
	"net/url"
	"strings"

	"github.com/xuedi/tvcast/internal/session"
	"github.com/xuedi/tvcast/internal/tv"
)

// The reasons a play VLC never showed did not start.
const (
	notFetched tv.Cause = "not-fetched" // the TV never asked for the stream
	otherAddr  tv.Cause = "other-addr"  // asked for from another address than the TV's
	notPlayed  tv.Cause = "not-played"  // fetched, not played
)

// withError is loc with the error for the page it leads to: a named cause as problem= and its
// adb line as detail=, anything else as error=.
func withError(loc string, err error) string {
	sep := "?"
	if strings.Contains(loc, "?") {
		sep = "&"
	}
	if p, ok := tv.Explain(err); ok {
		return loc + sep + "problem=" + url.QueryEscape(string(p.Cause)) + "&detail=" + url.QueryEscape(p.Detail)
	}
	return loc + sep + "error=" + url.QueryEscape(sentence(err))
}

// maxDetail is the most of adb's line taken from a page's query.
const maxDetail = 200

// problemFrom is the problem a page was sent with (withError); nil without one, or for a cause
// tvcast does not know.
func problemFrom(q url.Values) *tv.Problem {
	d := q.Get("detail")
	if len(d) > maxDetail {
		d = d[:maxDetail]
	}
	return tv.ProblemFor(tv.Cause(q.Get("problem")), d)
}

// unplayed is the problem of a play VLC never showed.
func (s *Server) unplayed(u *session.Unplayed) *tv.Problem {
	pub, addr := "the address in Settings", "the TV's address"
	if c := s.config(); c != nil {
		pub, addr = c.PublicURL, c.TV
	} else if s.Player != nil {
		pub, _ = s.Player.Settings()
	}
	if host, _, ok := strings.Cut(addr, ":"); ok {
		addr = host
	}
	switch {
	case u.RefusedFrom != "":
		return &tv.Problem{Cause: otherAddr, Title: "The stream was asked for from another address", Steps: []string{
			"VLC asked for it from " + u.RefusedFrom + ", and tvcast serves the stream only to the TV at " + addr + ".",
			"Has the TV a new address? Correct it in Settings, and give the TV a fixed address in your router.",
		}}
	case u.Fetched:
		return &tv.Problem{Cause: notPlayed, Title: "VLC got the stream but did not play it", Steps: []string{
			"See the TV's screen: VLC may say why.",
			"Try once more; if it fails again, try the file in FileFin's own player.",
		}}
	}
	return &tv.Problem{Cause: notFetched, Title: "VLC was started, but the TV did not fetch the stream", Steps: []string{
		"The TV asks for it at " + pub + ": is that address right (Settings, Address of tvcast for the TV)?",
		"Can the TV reach this machine: the same network, no firewall in between?",
	}}
}

// lastUnplayed is the problem of the last play when VLC never showed it, and nothing plays since.
func (s *Server) lastUnplayed(st tv.State) *tv.Problem {
	ss, ok := s.Sessions.Status()
	if !ok || ss.Running || ss.End != session.NeverStarted || ss.Unplayed == nil || st.Active() {
		return nil
	}
	return s.unplayed(ss.Unplayed)
}
