package bot

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const pageSize = 8

type CallbackQuery struct {
	ID   string `json:"id"`
	Data string `json:"data"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message Message `json:"message"`
}

// Only opaque, short-lived button IDs leave the server. The menu may live in
// the owner's DM while the subscription always belongs to the original topic.
type menu struct {
	bot        *Bot
	view, dest Destination
	title      string
	messageID  int64
	expires    time.Time
	actions    []choice
}
type choice struct {
	text    string
	run     func(*menu) error
	private bool
}

func button(text string, run func(*menu) error) choice { return choice{text: text, run: run} }
func back(m *menu) error                               { return m.home(0, "", "") }
func (m *menu) groupView() bool                        { return m.view.ChatID != m.bot.config.OwnerID }
func (m *menu) context() string {
	if m.groupView() || m.dest.ChatID == m.bot.config.OwnerID {
		return ""
	}
	title := m.title
	if title == "" {
		title = "Default group"
	}
	if m.dest.TopicID != 0 {
		title += fmt.Sprintf(" · topic %d", m.dest.TopicID)
	}
	return "\n<i>" + short(title, 90) + "</i>"
}

func (b *Bot) pruneMenus() {
	for id, m := range b.menus {
		if time.Now().After(m.expires) {
			delete(b.menus, id)
		}
	}
}

func (m *menu) show(text string, rows ...[]choice) error {
	b := m.bot
	if b.menus == nil {
		b.menus = make(map[string]*menu)
	}
	b.pruneMenus()
	id := rand.Text()
	var keyboard [][]InlineKeyboardButton
	var actions []choice
	for _, row := range rows {
		var keys []InlineKeyboardButton
		for _, action := range row {
			data := "m-" + id + "-" + strconv.Itoa(len(actions))
			key := InlineKeyboardButton{Text: action.text}
			if action.private {
				key.URL = "https://t.me/" + b.username + "?start=" + data
			} else {
				key.CallbackData = data
			}
			keys = append(keys, key)
			actions = append(actions, action)
		}
		keyboard = append(keyboard, keys)
	}
	msg, err := b.sendOrEdit(m.view, m.messageID, text+m.context(), keyboard)
	if err != nil {
		return err
	}
	// A new keyboard invalidates the previous buttons for that message.
	for key, old := range b.menus {
		if msg != 0 && old.view == m.view && old.messageID == msg {
			delete(b.menus, key)
		}
	}
	m.actions = actions
	m.messageID = msg
	m.expires = time.Now().Add(5 * time.Minute)
	b.menus[id] = m
	return nil
}

func (b *Bot) action(data string, private bool) (*menu, choice, bool) {
	b.pruneMenus()
	parts := strings.Split(data, "-")
	if len(parts) != 3 || parts[0] != "m" {
		return nil, choice{}, false
	}
	m := b.menus[parts[1]]
	index, err := strconv.Atoi(parts[2])
	if err != nil || m == nil || index < 0 || index >= len(m.actions) || m.actions[index].private != private {
		return nil, choice{}, false
	}
	return m, m.actions[index], true
}

func (b *Bot) openPrivate(data string) error {
	m, a, ok := b.action(data, true)
	owner := Destination{ChatID: b.config.OwnerID}
	if !ok {
		return b.post(owner, "Menu expired. Send /list again in the original chat.", nil)
	}
	dm := &menu{bot: b, view: owner, dest: m.dest, title: m.title}
	return a.run(dm)
}

func (b *Bot) handleUpdate(update Update) error {
	q := update.Callback
	if q == nil {
		return b.handle(update.Message)
	}
	answer := func(text string) error {
		_, err := b.telegram("answerCallbackQuery", url.Values{"callback_query_id": {q.ID}, "text": {text}})
		return err
	}
	if b.config.OwnerID == "" || strconv.FormatInt(q.From.ID, 10) != b.config.OwnerID {
		return answer("Only the bot owner can use this menu.")
	}
	m, a, ok := b.action(q.Data, false)
	if !ok || m.view.ChatID != strconv.FormatInt(q.Message.Chat.ID, 10) || m.messageID != q.Message.ID || m.messageID <= 0 {
		return answer("Menu expired. Send /list again.")
	}
	if err := answer(""); err != nil {
		return err
	}
	if a.run == nil {
		return nil
	}
	return a.run(m)
}

func page(items []choice, n int, goTo func(*menu, int) error) [][]choice {
	var rows [][]choice
	pages := (len(items) + pageSize - 1) / pageSize
	n = max(0, min(n, pages-1))
	for _, item := range items[n*pageSize : min(len(items), (n+1)*pageSize)] {
		rows = append(rows, []choice{item})
	}
	if pages > 1 {
		var nav []choice
		if n > 0 {
			nav = append(nav, button("‹", func(m *menu) error { return goTo(m, n-1) }))
		}
		nav = append(nav, button(fmt.Sprintf("%d / %d", n+1, pages), nil))
		if n+1 < pages {
			nav = append(nav, button("›", func(m *menu) error { return goTo(m, n+1) }))
		}
		rows = append(rows, nav)
	}
	return rows
}

func (m *menu) home(n int, filter, notice string) error {
	group, err := m.bot.groupMenu(m.dest.ChatID)
	if err != nil {
		return err
	}
	private := m.groupView() && !group
	if filter != "" {
		find := func(m *menu) error { return m.discover(filter) }
		if private {
			return m.show("<b>Repository search</b>", []choice{{"Open private menu", find, true}}, []choice{button("Back", back)})
		}
		return find(m)
	}
	watches, err := m.bot.watches(&m.dest)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("<b>Repositories</b> · %d watching", len(watches))
	if notice != "" {
		text += "\n\n" + notice
	}
	var items []choice
	for _, w := range watches {
		name := w.Repo
		if w.Branch != "" {
			name += " · " + w.Branch
		}
		if w.Paused {
			name += " · Paused"
		} else if w.AccessError {
			name += " · Check access"
		}
		items = append(items, choice{name, func(m *menu) error { return m.manage(w) }, private})
	}
	rows := page(items, n, func(m *menu, p int) error { return m.home(p, "", "") })
	rows = append(rows, []choice{{"+ Add repository", func(m *menu) error { return m.discover("") }, private}})
	rows = append(rows, []choice{{"Settings", (*menu).settings, private}})
	return m.show(text, rows...)
}

func (m *menu) settings() error {
	b := m.bot
	group, err := b.groupMenu(m.dest.ChatID)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("<b>Settings</b>\n\nCheck interval · %d seconds", b.config.Sleep)
	backRow := []choice{button("Back", back)}
	if m.dest.ChatID == b.config.OwnerID {
		return m.show(text+"\nMenu visibility · Private", backRow)
	}
	if m.groupView() && !group {
		return m.show(text, []choice{{"Open private settings", (*menu).settings, true}}, backRow)
	}
	visibility := "Private"
	if group {
		visibility = "Group"
	}
	toggle := func(m *menu) error {
		if group {
			return m.setVisibility(false)
		}
		return m.show("<b>Show menus in this group?</b>\n\nEveryone in every topic will be able to see names of accessible private repositories. Only you can change subscriptions.",
			[]choice{button("Enable group menus", func(m *menu) error { return m.setVisibility(true) })}, []choice{button("Back", (*menu).settings)})
	}
	return m.show(text, []choice{button("Menu visibility · "+visibility, toggle)}, backRow)
}

func (m *menu) setVisibility(group bool) error {
	if _, err := m.bot.db.Exec("INSERT OR REPLACE INTO menu_settings(chat_id,group_mode) VALUES(?,?)", m.dest.ChatID, group); err != nil {
		return err
	}
	for id, other := range m.bot.menus {
		if other.dest.ChatID == m.dest.ChatID {
			delete(m.bot.menus, id)
		}
	}
	return m.settings()
}

func (m *menu) discover(filter string) error {
	repos, warning := m.bot.repositories(filter)
	text := "<b>Select a repository</b>"
	if filter != "" {
		text += "\nSearch · " + short(filter, 60)
	}
	if warning != "" {
		text += "\n\n" + warning
	}
	if len(repos) == 0 && warning == "" {
		text += "\n\nNo matching repositories."
	}
	watches, err := m.bot.watches(&m.dest)
	if err != nil {
		return err
	}
	watching := map[string]bool{}
	for _, w := range watches {
		watching[w.Repo] = true
	}
	list := &picker{text: text, previous: back}
	for _, r := range repos {
		name := r.FullName
		if watching[name] {
			name += " ✓"
		}
		list.items = append(list.items, button(name, func(m *menu) error { return m.pickBranch(r, nil, list.reopen) }))
	}
	return list.show(m, 0)
}

// A picker is a paged list with a Back button. It remembers its page so that
// Back from a nested screen returns to the same place without refetching.
type picker struct {
	text     string
	items    []choice
	current  int
	previous func(*menu) error
}

func (p *picker) show(m *menu, n int) error {
	pages := max(1, (len(p.items)+pageSize-1)/pageSize)
	p.current = max(0, min(n, pages-1))
	rows := page(p.items, p.current, p.show)
	rows = append(rows, []choice{button("Back", p.previous)})
	return m.show(p.text, rows...)
}

func (p *picker) reopen(m *menu) error { return p.show(m, p.current) }

func (m *menu) failure(err error) error {
	return m.show("Unable to complete this action. "+html.EscapeString(err.Error()), []choice{button("Back", back)})
}

var errStale = errors.New("This subscription has changed. Open /list again.")

func (m *menu) manage(selected Watch) error {
	watches, err := m.bot.watches(&m.dest)
	if err != nil {
		return err
	}
	for _, w := range watches {
		if w.Repo != selected.Repo || w.Branch != selected.Branch {
			continue
		}
		display := m.bot.displayWatch(w)
		status, toggle := "Enabled", "Pause notifications"
		if w.Paused {
			status, toggle = "Paused", "Resume notifications"
		} else if w.AccessError {
			status = "Check access"
		}
		text := fmt.Sprintf("%s\n\nLast tracked · <a href=\"https://github.com/%s/commit/%s\">%s</a>\nNotifications · %s", display.label(), w.Repo, w.SHA, w.SHA[:7], status)
		change := func(m *menu) error {
			info := m.bot.displayWatch(Watch{Repo: w.Repo})
			return m.pickBranch(repository{FullName: w.Repo, DefaultBranch: info.Branch}, &w, func(m *menu) error { return m.manage(w) })
		}
		remove := func(m *menu) error {
			return m.show("Stop watching "+display.label()+"?", []choice{button("Confirm unwatch", func(m *menu) error {
				removed, err := m.bot.removeWatch(w)
				if err != nil {
					return err
				}
				if !removed {
					return m.failure(errStale)
				}
				return m.home(0, "", "Stopped watching "+display.label())
			})}, []choice{button("Back", func(m *menu) error { return m.manage(w) })})
		}
		return m.show(text, []choice{button("Change branch", change)}, []choice{button(toggle, func(m *menu) error { return m.pause(w) })}, []choice{button("Unwatch", remove)}, []choice{button("Back", back)})
	}
	return m.failure(errStale)
}

func (m *menu) pause(w Watch) error {
	// Resuming starts at the current tip instead of replaying the paused interval.
	var result sql.Result
	var err error
	if w.Paused {
		head, etag, readErr := m.bot.latest(Watch{Repo: w.Repo, Branch: w.Branch})
		if readErr != nil {
			return m.failure(readErr)
		}
		result, err = m.bot.db.Exec(`UPDATE watches SET paused=0,sha=?,etag=?,access_error=0
            WHERE chat_id=? AND topic_id=? AND repo=? AND branch=? AND paused=1`,
			head.SHA, etag, m.dest.ChatID, m.dest.TopicID, w.Repo, w.Branch)
	} else {
		result, err = m.bot.db.Exec(`UPDATE watches SET paused=1
            WHERE chat_id=? AND topic_id=? AND repo=? AND branch=? AND paused=0`,
			m.dest.ChatID, m.dest.TopicID, w.Repo, w.Branch)
	}
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return m.failure(errStale)
	}
	return m.manage(w)
}

func (m *menu) pickBranch(repo repository, old *Watch, previous func(*menu) error) error {
	branches, err := m.bot.branches(repo.FullName)
	if err != nil {
		return m.failure(err)
	}
	var items []choice
	for _, branch := range branches {
		name := branch
		if branch == "" {
			name = "Follow default"
			if repo.DefaultBranch != "" {
				name += " · " + repo.DefaultBranch
			}
		}
		if old != nil && branch == old.Branch {
			name += " ✓"
		}
		items = append(items, button(name, func(m *menu) error {
			return m.subscribe(Watch{Destination: m.dest, Repo: repo.FullName, Branch: branch}, old)
		}))
	}
	list := &picker{text: "<b>" + repo.FullName + "</b>\n\nSelect a branch", items: items, previous: previous}
	return list.show(m, 0)
}

func (m *menu) subscribe(w Watch, old *Watch) error {
	b := m.bot
	if old != nil && old.Branch == w.Branch {
		return m.manage(*old)
	}
	head, etag, err := b.latest(w)
	if err != nil {
		return m.failure(err)
	}
	var result sql.Result
	if old == nil {
		result, err = b.db.Exec(insertWatch+" ON CONFLICT DO NOTHING", m.dest.ChatID, m.dest.TopicID, w.Repo, w.Branch, head.SHA, etag, false)
	} else {
		result, err = b.db.Exec(`UPDATE OR IGNORE watches SET branch=?,sha=?,etag=?,access_error=0
        WHERE chat_id=? AND topic_id=? AND repo=? AND branch=?`, w.Branch, head.SHA, etag, m.dest.ChatID, m.dest.TopicID, w.Repo, old.Branch)
	}
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		if old != nil {
			return m.failure(errors.New("Branch already watched or subscription changed."))
		}
		return m.manage(w)
	}
	notice := "Watching " + b.displayWatch(w).label()
	if m.view != m.dest {
		if err := b.post(m.dest, notice, nil); err != nil {
			notice += "\nCould not post confirmation. Check the bot's permissions in this chat."
		}
	}
	return m.home(0, "", notice)
}
