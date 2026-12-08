package mail

import (
	"context"
	"slices"

	"git.mehdix.org/alborz"
)

const settingsKey = "base.settings"

const (
	// Named for the warming code, which has no context to read a profile from.
	defaultMessagesPerPage = alborz.DefaultMessagesPerPage
	maxSignature           = 2048
	MaxSignatures          = 20
	maxSignatureName       = 60
	maxFullName            = 512
)

// Signature is one of an account's sign-offs, written under the "-- " delimiter.
type Signature struct {
	Name string
	Text string
}

type Settings struct {
	// Signatures belong to the account, not an identity: the writer picks the persona per message.
	Signatures []Signature
	// DefaultSignature names the one a new message starts with; empty means none.
	DefaultSignature string
	From             string
	// Identities are the other addresses this mailbox may send as, bare or "Name <address>".
	Identities    []string
	Subscriptions []string

	// TrustedAuthServ is the authserv-id whose Authentication-Results verdict is read; empty uses SuggestAuthServ.
	TrustedAuthServ string

	// IndexedSearch is the reader stating the server has a full-text index it does not announce.
	IndexedSearch bool

	// NoJunkRescue turns off moving vouched-for mail from contacts out of Junk (ADR 106).
	NoJunkRescue bool
	// JunkRescuePrevious counts Previous recipients as contacts for it: a reply is not trust.
	JunkRescuePrevious bool

	// Unmerged are the merged folders, by role, this account is left out of (ADR 80).
	Unmerged []string
	// MergedIn are the folders outside the roles whose rows join the merged inbox.
	MergedIn []string
}

// Merges says whether the account's folder for a merged folder feeds it.
func (s *Settings) Merges(role string) bool { return !slices.Contains(s.Unmerged, role) }

// Joined says whether a folder's rows join the merged inbox.
func (s *Settings) Joined(folder string) bool { return slices.Contains(s.MergedIn, folder) }

// ChooseMerged takes the ticked rows of those the form showed. A role left unticked is left out of
// the merged folders; a folder ticked joins the merged inbox. A row the form did not show keeps its
// choice, so a rail that lists one account's folders does not clear another's.
func ChooseMerged(ctx context.Context, l *alborz.Login, shown, ticked []string) error {
	return UpdateSettings(ctx, l, func(s *Settings) error {
		var roles, folders []string
		for _, row := range shown {
			if slices.Contains(Roles, row) {
				roles = append(roles, row)
			} else {
				folders = append(folders, row)
			}
		}
		s.Unmerged = alborz.Untick(s.Unmerged, roles, ticked)
		s.MergedIn = joinIn(s.MergedIn, folders, ticked)
		return nil
	})
}

// joinIn is the shown folders that are ticked, keeping those the form did not show.
func joinIn(kept, shown, ticked []string) []string {
	kept = slices.DeleteFunc(slices.Clone(kept), func(v string) bool { return slices.Contains(shown, v) })
	for _, v := range shown {
		if slices.Contains(ticked, v) {
			kept = append(kept, v)
		}
	}
	return kept
}

func LoadSettings(ctx context.Context, s alborz.Store) (*Settings, error) {
	settings := &Settings{}
	if err := s.Get(ctx, settingsKey, settings); err != nil && err != alborz.ErrNoStoreEntry {
		return nil, err
	}
	return settings, nil
}

// UpdateSettings has edit change the account's settings as stored, taking turns with every other change.
func UpdateSettings(ctx context.Context, l *alborz.Login, edit func(*Settings) error) error {
	s := &Settings{}
	return l.Update(ctx, settingsKey, s, func() error { return edit(s) })
}

// Check names the limit the settings break, as a locale key and the limit, or "".
func (s *Settings) Check() (string, int) {
	switch {
	case len(s.Signatures) > MaxSignatures:
		return "form.signaturecount", MaxSignatures
	case len(s.From) > maxFullName:
		return "form.namelong", maxFullName
	}
	for _, sig := range s.Signatures {
		if len(sig.Text) > maxSignature {
			return "form.signaturelong", maxSignature
		}
		if len(sig.Name) > maxSignatureName {
			return "form.signaturenamelong", maxSignatureName
		}
	}
	return "", 0
}

// SignatureNamed is the signature of that name.
func (s *Settings) SignatureNamed(name string) (Signature, bool) {
	for _, sig := range s.Signatures {
		if sig.Name == name {
			return sig, true
		}
	}
	return Signature{}, false
}
