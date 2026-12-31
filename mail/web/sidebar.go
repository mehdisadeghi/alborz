package web

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"git.mehdix.org/alborz/mail"
	"git.mehdix.org/alborz/web"
	"github.com/emersion/go-imap/v2"
)

func (p *plugin) handleSidebar(ctx *web.Context) error {
	base := web.NewBaseRenderData(ctx)
	page := ctx.QueryParam("path")
	if !strings.HasPrefix(page, "/") || strings.HasPrefix(page, "//") {
		page = ctx.Path("mail.mailbox", "INBOX")
	}
	at, err := url.Parse(page)
	if err != nil {
		return web.NewError(http.StatusBadRequest, err)
	}
	u := *base.GlobalData.URL
	u.Path, u.RawPath = at.Path, at.RawPath
	q := u.Query()
	q.Del("path")
	u.RawQuery = web.Query(q)
	base.GlobalData.URL = &u
	base.GlobalData.Path = ctx.Server.PageSegments(at.EscapedPath())
	_, values, _ := ctx.Server.Match(at)
	folder := values["mbox"]
	view, err := readViewValue(web.ReadListState(ctx).View)
	if err != nil {
		return err
	}
	sb, err := p.Rail(ctx.Login)
	if err != nil {
		return err
	}
	sb = sb.Clone()
	sb.Active = sb.Statuses[folder]
	data := assembleIMAPBase(ctx, base, folder, sb, view)
	data.SidebarAccounts = p.sidebarAccounts(ctx)
	return ctx.Render(http.StatusOK, "mail-rail", data)
}

type IMAPBaseRenderData struct {
	web.BaseRenderData
	CategorizedMailboxes mail.CategorizedMailboxes
	Mailboxes            []mail.MailboxInfo
	Mailbox              *mail.MailboxStatus
	Inbox                *mail.MailboxStatus
	Subscriptions        map[string]*mail.MailboxStatus
	// ListView is the rail row a non-folder page answers to; not "View", which the message page uses.
	ListView string
	// Crumb is the folder chain the page's crumb names under Email.
	Crumb []CrumbLink

	// SidebarAccounts is every account's folder tree; empty with a single account.
	SidebarAccounts []AccountSidebar
}

// AllUnseen sums the accounts' unseen counts for one role of the merged rail.
func (d *IMAPBaseRenderData) AllUnseen(role string) int {
	sum := 0
	for _, acc := range d.SidebarAccounts {
		c := acc.Categorized.Common
		var details *mail.MailboxDetails
		switch role {
		case "INBOX":
			details = c.Inbox
		case "Drafts":
			details = c.Drafts
		case "Sent":
			details = c.Sent
		case "Junk":
			details = c.Junk
		case "Trash":
			details = c.Trash
		case "Archive":
			details = c.Archive
		}
		if details != nil && details.Info != nil && details.Info.InMerged && details.Info.Unseen > 0 {
			sum += details.Info.Unseen
		}
	}
	return sum
}

// Unread is the unread mail in the inbox of every account the rail shows, for the app's badge.
func (d *IMAPBaseRenderData) Unread() int {
	if len(d.SidebarAccounts) > 0 {
		return d.AllUnseen("INBOX")
	}
	if in := d.Inbox; in != nil && in.StatusData != nil && in.NumUnseen != nil {
		return int(*in.NumUnseen)
	}
	return 0
}

// AccountSidebar is one account's folder tree for the mail aside.
type AccountSidebar struct {
	Account     string
	Categorized mail.CategorizedMailboxes
}

func (p *plugin) sidebarAccounts(ctx *web.Context) []AccountSidebar {
	logins := ctx.Logins()
	if len(logins) < 2 {
		return nil
	}
	var accounts []AccountSidebar
	for _, s := range logins {
		sb, err := p.Rail(s)
		if err != nil {
			ctx.Logger().Printf("sidebar for %q: %v", s.Username(), err)
			continue
		}
		settings, err := mail.LoadSettings(ctx.Request().Context(), s.Store())
		if err != nil {
			ctx.Logger().Printf("merged folders of %q: %v", s.Username(), err)
			settings = &mail.Settings{}
		}
		sb = sb.Clone()
		for i := range sb.Mailboxes {
			mbox := &sb.Mailboxes[i]
			mbox.Merge = mbox.MergedRole()
			if mbox.Merge == "" && mbox.CanJoinMerged() {
				mbox.Merge, mbox.InMerged = mbox.Name(), settings.Joined(mbox.Name())
				continue
			}
			mbox.InMerged = settings.Merges(mbox.Merge)
		}
		ib := assembleIMAPBase(ctx, &web.BaseRenderData{}, "", sb, "")
		accounts = append(accounts, AccountSidebar{
			Account:     s.Username(),
			Categorized: ib.CategorizedMailboxes,
		})
	}
	return accounts
}

func assembleIMAPBase(ctx *web.Context, base *web.BaseRenderData, mboxName string, sb mail.Rail, view string) *IMAPBaseRenderData {
	base.GlobalData.HasRail = true
	if mboxName != "" {
		sb.Statuses[mboxName] = sb.Active
	}
	sb.Statuses["INBOX"] = sb.Inbox

	var categorized mail.CategorizedMailboxes
	for i := range sb.Mailboxes {
		if sb.Active != nil && sb.Mailboxes[i].Name() == sb.Active.Mailbox && view == "" {
			sb.Mailboxes[i].Active = true
		}
		sb.Mailboxes[i].Label = sb.Mailboxes[i].Name()
		if role := sb.Mailboxes[i].Role(); role != "" {
			sb.Mailboxes[i].Label = ctx.T("aside." + role)
		}
		if sb.Active != nil && sb.Mailboxes[i].Name() == sb.Active.Mailbox {
			sb.Active.Label = sb.Mailboxes[i].Label
		}
		status := sb.Statuses[sb.Mailboxes[i].Name()]
		if status != nil {
			sb.Mailboxes[i].Unseen = int(*status.NumUnseen)
			sb.Mailboxes[i].Total = int(*status.NumMessages)
		}
		categorized.Append(sb.Mailboxes[i], status)
	}
	categorized.Trim()

	return &IMAPBaseRenderData{
		BaseRenderData:       *base,
		CategorizedMailboxes: categorized,
		Mailboxes:            sb.Mailboxes,
		Inbox:                sb.Inbox,
		Mailbox:              sb.Active,
		Subscriptions:        sb.Statuses,
		ListView:             view,
		Crumb:                mailboxCrumb(sb.Mailboxes, mboxName, func(name string) string { return ctx.Path("mail.mailbox", name) }),
	}
}

func (p *plugin) newIMAPBaseRenderData(ctx *web.Context,
	base *web.BaseRenderData) (*IMAPBaseRenderData, error) {

	mboxName := mailboxRef(ctx)

	settings, err := loadAccountSettings(ctx)
	if err != nil {
		return nil, err
	}

	sb, err := mail.LoadRail(ctx.Request().Context(), ctx.Login, settings, mboxName)
	if err != nil {
		return nil, err
	}

	view, err := readViewValue(web.ReadListState(ctx).View)
	if err != nil {
		return nil, err
	}
	ibase := assembleIMAPBase(ctx, base, mboxName, sb, view)
	ibase.SidebarAccounts = p.sidebarAccounts(ctx)
	return ibase, nil
}

// CrumbLink is one step of the path a page shows above itself.
type CrumbLink struct {
	Label string
	URL   string
}

// Steps are named by path segment: a custom folder's Label is its whole wire name. folder is a folder's address.
func mailboxCrumb(mailboxes []mail.MailboxInfo, name string, folder func(string) string) []CrumbLink {
	if name == "" {
		return nil
	}
	var crumb []CrumbLink

	byName := make(map[string]*mail.MailboxInfo, len(mailboxes))
	delim := rune(0)
	for i := range mailboxes {
		byName[mailboxes[i].Name()] = &mailboxes[i]
		if delim == 0 {
			delim = mailboxes[i].Delim
		}
	}

	parts := []string{name}
	if delim != 0 {
		parts = strings.Split(name, string(delim))
	}
	for i := range parts {
		step := CrumbLink{Label: parts[i]}
		path := strings.Join(parts[:i+1], string(delim))
		if mbox, ok := byName[path]; ok {
			if mbox.Role() != "" {
				step.Label = mbox.Label
			}
			if !slices.Contains(mbox.Attrs, imap.MailboxAttrNoSelect) {
				step.URL = folder(mbox.Name())
			}
		}
		crumb = append(crumb, step)
	}
	return crumb
}

// handleMerged keeps which of an account's role folders feed the merged folders, and which of its
// folders join the merged inbox, and lands back where the tick was.
func (p *plugin) handleMerged(ctx *web.Context) error {
	form, err := formParams(ctx)
	if err != nil {
		return err
	}
	sb, err := p.Rail(ctx.Login)
	if err != nil {
		return err
	}
	for _, row := range form["shown"] {
		if slices.Contains(mail.Roles, row) {
			continue
		}
		if !slices.ContainsFunc(sb.Mailboxes, func(m mail.MailboxInfo) bool {
			return m.Name() == row && m.CanJoinMerged()
		}) {
			return web.NewError(http.StatusBadRequest, fmt.Sprintf("%q is not a folder of this account", row))
		}
	}
	to := ctx.NextOr(ctx.Path("mail.mailbox", "INBOX"))
	if u, err := url.Parse(to); err == nil {
		to = web.FirstPage(u)
	}
	// The rail and the list come back holding what was chosen. The merged
	// membership is in the listing keys, but a choice that reverts to a
	// previously seen key would serve what is held; drop it so the page
	// the redirect lands on reads the new membership.
	err = mail.ChooseMerged(ctx.Request().Context(), ctx.Login, form["shown"], form["merged"])
	if err == nil {
		p.DropListings(ctx.Login.Username())
	}
	return ctx.SaveQuietRedirect(err, to)
}
