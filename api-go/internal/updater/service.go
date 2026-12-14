package updater

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Service is what the app's update page asks.
type Service struct {
	Client  *Client // nil: no updater set up
	Version string  // the version of this build
	// Command is this install's way to update by hand; {version} is filled in.
	Command string
	// BacksUp says that the app's data is copied before an update.
	BacksUp bool
	// Releases and Guide are links for people.
	Releases, Guide string
}

// View is the answer for the page.
type View struct {
	Version     string  `json:"version"`
	Command     string  `json:"command,omitempty"`
	BacksUp     bool    `json:"backs_up"`
	Releases    string  `json:"releases_url"`
	Guide       string  `json:"guide_url"`
	Unreachable bool    `json:"unreachable"` // the updater didn't answer
	Status      *Status `json:"status"`      // null without one
}

var release = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// View never fails: an error means the updater didn't answer, and is for the log.
func (s *Service) View(ctx context.Context) (*View, error) {
	v := &View{Version: s.Version, Command: s.command(""), BacksUp: s.BacksUp, Releases: s.Releases, Guide: s.Guide}
	if s.Client == nil {
		return v, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	st, err := s.Client.Status(ctx)
	if err != nil {
		v.Unreachable = true
		return v, err
	}
	if !strings.HasPrefix(st.URL, "https://") { // it becomes a link
		st.URL = ""
	}
	v.Status, v.Command = st, s.command(st.Latest)
	return v, nil
}

// command is shown to be copied, so anything that isn't plainly a version
// stays out of it.
func (s *Service) command(version string) string {
	if !release.MatchString(version) {
		version = "VERSION"
	}
	return strings.ReplaceAll(s.Command, "{version}", version)
}

// Start asks for the update to version to, and gives the HTTP status and the
// message for the person if that fails. err is for the log.
func (s *Service) Start(ctx context.Context, to string) (status int, msg string, err error) {
	if s.Client == nil {
		return http.StatusConflict, "No updater is set up", nil
	}
	if !release.MatchString(to) {
		return http.StatusBadRequest, "That isn't a version", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	err = s.Client.Update(ctx, to)
	var no *Refused
	switch {
	case err == nil:
		return http.StatusAccepted, "", nil
	case errors.As(err, &no):
		return http.StatusConflict, "Not updating: " + no.Msg, err
	}
	return http.StatusBadGateway, "The updater didn't answer", err
}
