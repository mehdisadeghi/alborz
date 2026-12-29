# Changelog

## [Unreleased]

### Added

- First-run setup saves one provider for a single account, so a username
  without a domain signs in; further accounts are saved per domain as before.
  A provider table may be combined with domain tables: a domain's logins go
  to its own servers, and every other address goes to the provider.
- Finishing setup with an address but no servers looks that address up
  instead of refusing it with a host error. The next-address step offers
  only Find servers; the public address and proxy choices stay on the
  review step.
- A default outgoing account in Settings: a new message started under All
  accounts is written from it.
- Collection pickers show the chosen collection's colour.
- An emoji picker in the compose editor's toolbar, with search and recently
  used emoji, for rich and plain text.
- A brands add-on that warns when a sender's name says a known brand and the
  address is at another domain.
- A device password can be limited to chosen calendars, task lists, journals
  and address books.
- With encryption on, a device password limited to chosen collections holds
  the keys of those collections only, not the account's key.
- Contacts' birthdays, anniversaries and labelled dates appear as a read-only
  Birthdays calendar.
- A collection can be copied to another place or account from its own page:
  into an existing collection or a new one.
- A folder that is no role joins the merged inbox on one tick of the rail, so
  mail a sieve script files away from the inbox is read with it. Its rows name
  the folder they came from, and unticking takes them out.
- The subject on a message's page is a link to the folder narrowed to that
  subject, so the repetitive mail that shares one — codes, delivery notices —
  is swept from a single page.
- The compose page has Discard: it leaves and deletes the draft, the one being
  edited and the autosave's copy, so a half-written message can be thrown away
  from the page that wrote it.
- `-error-prefix` leads the lines alborz failed at with a log level, such as
  `<3>`, the syslog level for an error; the packaged unit sets it, so
  `journalctl -u alborz -p err` lists the failures alone. A 4xx stays a plain
  line, being the request's fault, and alborz writes plain lines throughout
  when no prefix is set.
- A birthday or anniversary typed in Solar Hijri is kept in that calendar, so
  it comes round on the day that calendar gives it each year, not on the
  Gregorian day it first landed on: Farvardin 1 falls on 20 March in the years
  the Gregorian calendar has a leap day. A form asks for the date in the
  calendar the card counts it in and offers the reader's other calendar beside
  it, so the day is typed in either and a card keeps its calendar when the
  form is saved as shown.

### Changed

- The header search asks the server as the reader types no more: the dialog's
  form is a plain search, as it is with scripting off. Swiping between list
  pages and calendar dates is gone with it; the pager's links and the keys
  remain.
- A search asks each bare word on its own, so `report design` finds a message
  with the two words anywhere; it used to ask for the words joined as one
  string, which matched nothing. A quoted phrase is still one string.
- Every empty list says `Nothing here.`. The words each place had are gone: the
  trash's "Nothing is deleted.", the day's, tasks', the journal's, the filters',
  devices', signatures', starred and unread mail. A string that carried
  information beyond emptiness keeps it: the passkey page says the browser does
  not lock, the auto-reply page says only one can be active at a time.

### Fixed

- Without JavaScript, a session with a passkey shows its pages instead of
  the lock screen; the server still answers every request with the lock once
  the session locks.
- Compose without JavaScript keeps the files chosen when the form comes back,
  lets a held file be unticked, and sends the text typed into a reopened rich
  draft rather than its old HTML.
- Without JavaScript, the settings and the event form say that times are in
  UTC, closing the tour keeps it from opening at every sign-in, the gesture
  switches are hidden, the secondary calendar never offers the primary, and an
  action on no ticked contact, task or event says so; a message's HTML body
  shows when its script fails to load.
- A draft written as another signed-in account reopens and is sent as that
  account, not as the account that keeps the draft.
- An identity two signed-in accounts list stays with the account chosen in
  From when the compose form comes back.
- A calendar or address book that another client makes, or restores on its
  server, appears without a restart: within about two minutes for calendars
  and ten for address books.
- A compose form posted again after its send took the uploads away answers with
  the form saying the attachment is no longer held, not a server error, and the
  message is not sent twice.
- A reply kept in Sent, or one that came back to the inbox, is named by the message it answers, and
  the message a reply answers is named by it: the conversation is read from the page it is opened on,
  in either direction.
- `newer_than:2D` and `older_than:3W` are read like `2d` and `3w`.
- Search in events, tasks, the journal and the mail rows shown while typing
  ignores case in every script: `STRASSE` finds `Straße` and `ISTANBUL` finds
  `İstanbul`. Mail text is matched by the IMAP server, as that server folds
  it.
- A contacts search ignores case the same way, reads every e-mail address of a
  card and understands `-word` and quoted phrases.
- Recipient suggestions match in any case, whatever the browser's language.
- A search reads the Arabic `ي` and `ك` as the Persian `ی` and `ک`.
- A calendar or task list opened from Tasks or Journal keeps that section: its
  rail, breadcrumb and every action return there.
- Deleting a collection states what it holds, kind by kind, and names what it
  holds beyond the list it was opened from.
- Collection pickers name each collection's place and who shares it.
- A link whose words name one host and whose click reaches another is a warning sign: a caution alone, an alarm beside a borrowed name or a bucket.
- A new calendar, task list, journal or address book is made in the account
  whose list asked for it and lands on the list that shows it; the form names
  account and place in one picker and refuses a submission with no place
  chosen.
- A message whose style sheet has a stray `;` between rules, as in
  `p{margin:0};`, opens, without that sheet; it used to keep the server busy
  and never appear.
- The quick-add line stays on one row on a phone.
- A quick-add event without a date goes on the day in view.
- The calendar's New shows on the phone bar and opens on the day in view.
- Copy and move no longer open on the collection the object is already in.
- A server that did not answer is named with its service, host and account and
  the cause: timed out, connection refused, name not found, certificate not
  accepted, connection closed, or the time it asked to wait until.
- An inline style with an empty declaration, as in `color:red;;`, is kept; it
  used to be dropped whole.
- Actions on tasks, journal, contacts and the agenda return to the list as it
  was narrowed: collection, account, view, sort and page, also after the rail
  or a menu redraws the list; a search keeps the rest of the list's address.
- Marking a task done on its page, moving or emptying mail, New on a filters
  or settings list and a refused form return to the list they came from; a
  script can be saved from the merged filters list.
- A read-only device password tells its client that it may not write, so the
  client shows calendars and address books as read only instead of failing on
  save.
- An address signs in to one account however it is capitalised, so a password
  change signs out its sessions under every spelling.
- A password change signs the account's other browsers out before this one
  signs in again, so they are signed out even when that sign-in fails.
- A sign-in the mail server accepted just before a password change is refused
  instead of staying signed in with the old password.
- A connection that sends no request headers within 10 seconds, or sits idle
  for 3 minutes, is closed instead of being held open.
- A calendar or contacts client that reaches an alborz before any browser has
  signed the account in finds the account's encryption first: what it writes
  goes under the account's key, and it is answered 423 while its password
  does not open that key.
- An account key kept in alborz's own file that no longer reads signs the
  account in locked, as one kept on the mail server does, instead of counting
  as no key.
- An account's new key pair is used only once it is written to the data file,
  so a failed write leaves nothing sealed to a key that is lost at the next
  start.
- After a password change the old password no longer opens alborz's own
  calendar and contacts server; it did for up to five minutes.
- The contact page shows a birthday on its day in every time zone.
- Restoring a deleted object from the trash of an account the page is in,
  which is not the session's first, writes it back as that account; the
  first login cannot write in a collection it does not own, and the restore
  answered that it was not saved.
- New on a list narrowed to one collection opens its form on that collection,
  as the list shows it, not on the first of the account.
- The trash names what it deleted by what the object says: a contact's name, an
  event's summary, a journal's first line. An object that says nothing is named
  as untitled, not by the identifier its file carries; the file stays on the row
  to read over, and the day it went is told as how long ago.
- An address book is made on a server that does not keep InfCloud's colour: the
  colour is dropped and the book is made. A rename keeps its name the same way.
- A server's refusal is read as its own words, not as the XML around it.

## [0.20.0] - 2026-10-31

### Added

- French and Arabic interface languages.
- A header language menu, and a person menu listing the accounts, All
  accounts, Add account, Settings, Keyboard shortcuts, the tour and Sign out
  of all accounts.
- Signatures, Servers, Sessions and Notifications list every signed-in
  account's rows under All accounts; a new signature there asks for its account.
- Windows and macOS desktop launchers with native menus and installation
  packages; an owner-only first-run setup with DNS discovery and verified TLS,
  TOML configuration with `LBRZ_` overrides and automatic encryption keys.
- A header lock action that keeps accounts signed in and hides every open tab,
  counting scrolling and input within HTML email as activity.
- Choose full account addresses or stable color strips in multi-account lists;
  hiding addresses compacts the rows. Single-account records show neither.
- An optional phone bottom bar with the sections and the page's primary
  action; less frequent sections sit under More.
- Configurable swipe actions on list rows, and swipes between pages and
  calendar periods; deleting anything but mail by swipe asks first.
- Copy and move events, contacts, tasks and journal entries between
  collections and accounts.
- Calendar quick add understands everyday date phrases in each language.
  Tasks take subtasks: the parent is set in the edit form, and the task page
  lists its subtasks.
- Weather icons for the coming days in the calendar month view.
- Mail notifications show a preview with Mark read and Trash actions and can be
  turned on per account; event reminders name the event.
- A preferred start page.
- A focus button fills the window with the writing area in mail and journal
  entries; the minimize button or Back leaves it.
- Alborz instances announce themselves to each other through the mail
  server, so collections kept on another Alborz are found there.

### Changed

- Calendar, contact, task and journal rails group collections under a heading
  for each place they are kept; the account heading opens all its collections
  and replaces the All row. Breadcrumbs name All accounts or the account,
  never both.
- Calendar views have a title row above the toolbar; the list view always
  shows the whole month, and quick add is offered on the list and day views only.
- The header holds only icon buttons; the system colour scheme has a sun-moon
  icon. The phone drawer holds the account rows with their color legend,
  Settings and Sign out of all accounts. Signing out of a single account is on
  Sessions.
- The “Sent by Alborz Webmail” line is pre-filled, translated and editable under
  the signature in new mail, replies and forwards instead of added at sending.
- Cc, Bcc and Reply to share one section in compose, open when any holds an
  address. Files dropped anywhere on the page attach; Ctrl+A on a message
  selects only its body.
- Browser history: opening a page adds an entry, list refinements (filter,
  sort, page, view) replace it, and actions such as done, star and colour add none.
- The listening address is printed at start.

### Fixed

- Calendar and contact discovery uses the server a mail host's well-known
  address redirects to, and a server named by the account that is this Alborz
  is no longer listed twice.
- Passkeys are validated against the configured public URL behind reverse
  proxies; remembered sign-ins are renewed by activity.
- New mail, events, tasks, journal entries and contacts preselect the account
  in view; recipient suggestions come from every signed-in account's address books.
- Enter in a compose field sends instead of applying the signature. Upload
  rows, upload errors and the draft notice are translated, and dates and counts
  in labels use the reader's digits.
- Page links keep the mail subfolder path and folder names holding a slash;
  printed HTML mail paginates without clipping; mail search and starred views
  keep their sidebar.
- Hidden collections are no longer offered as destinations; ticking a calendar
  on the day page's rail works; imported and absolute alarms and long repeat
  spans fire at the right times.
- Every sidebar shows All accounts and each account with its own Starred, as
  mail does, and lists its actions after all items. Header icons share one
  spacing, form actions sit on one row or stack together, account pickers read
  left to right, and collection columns leave summaries the free space.
- On phones, list stars and dates align, the drawer closes after a rail tap in
  every section, the bottom bar returns when the keyboard closes, and overflow
  menus stay reachable in short viewports.

### Security

- Listeners use plain TCP instead of Go's default Multipath TCP on Linux,
  closing the published remote code execution path of CVE-2026-98432.
- HTML mail is parsed with golang.org/x/net v0.62.0, fixing a raw-text
  rendering flaw in the sanitizer and quadratic parsing of crafted text nodes
  (GO-2026-6866, GO-2026-6860).
