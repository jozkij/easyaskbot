package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"
)

const modelsPerPage = 8

type session struct {
	busy    sync.Mutex // один запрос к ИИ на чат за раз
	mu      sync.Mutex // защищает model и history
	model   string
	history []ChatMsg
}

type Bot struct {
	cfg *Config
	tg  *Telegram
	or  *OpenRouter
	me  *User

	mu       sync.Mutex
	sessions map[int64]*session

	groupsMu sync.Mutex
	groups   map[int64]groupCheck // кэш: есть ли в группе кто-то из ALLOWED_USER_IDS
}

type groupCheck struct {
	ok    bool
	until time.Time
}

func NewBot(cfg *Config, tg *Telegram, or *OpenRouter, me *User) *Bot {
	return &Bot{cfg: cfg, tg: tg, or: or, me: me, sessions: map[int64]*session{}, groups: map[int64]groupCheck{}}
}

func (b *Bot) session(chatID int64) *session {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.sessions[chatID]
	if !ok {
		s = &session{model: b.cfg.DefaultModel}
		b.sessions[chatID] = s
	}
	return s
}

var botCommands = []BotCommand{
	{Command: "ask", Description: "Спросить ИИ (работает в группе без упоминания)"},
	{Command: "models", Description: "Выбрать бесплатную модель"},
	{Command: "model", Description: "Текущая модель / задать: /model <id>"},
	{Command: "reset", Description: "Забыть контекст разговора"},
	{Command: "id", Description: "Показать ID чата и твой ID"},
	{Command: "help", Description: "Помощь"},
}

// allowed: бот приватный. Отвечаем, если:
//   - автор в ALLOWED_USER_IDS, или
//   - чат в ALLOWED_CHAT_IDS, или
//   - это группа, в которой состоит кто-то из ALLOWED_USER_IDS (проверяется через Telegram API).
//
// Пустые списки = никому (кроме /id).
func (b *Bot) allowed(ctx context.Context, m *Message) bool {
	if (m.From != nil && b.cfg.AllowedUsers[m.From.ID]) || b.cfg.AllowedChats[m.Chat.ID] {
		return true
	}
	if m.Chat.Type != "group" && m.Chat.Type != "supergroup" {
		return false
	}
	return b.ownerInGroup(ctx, m.Chat.ID)
}

func (b *Bot) ownerInGroup(ctx context.Context, chatID int64) bool {
	b.groupsMu.Lock()
	c, ok := b.groups[chatID]
	b.groupsMu.Unlock()
	if ok && time.Now().Before(c.until) {
		return c.ok
	}

	found := false
	for uid := range b.cfg.AllowedUsers {
		status, err := b.tg.GetChatMemberStatus(ctx, chatID, uid)
		if err != nil {
			continue
		}
		if status == "creator" || status == "administrator" || status == "member" || status == "restricted" {
			found = true
			break
		}
	}
	ttl := 10 * time.Minute
	if !found {
		ttl = time.Minute // если тебя только что добавили — не ждать долго
	}
	b.groupsMu.Lock()
	b.groups[chatID] = groupCheck{ok: found, until: time.Now().Add(ttl)}
	b.groupsMu.Unlock()
	return found
}

func (b *Bot) HandleUpdate(ctx context.Context, u Update) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic in update %d: %v", u.UpdateID, r)
		}
	}()
	switch {
	case u.Message != nil:
		b.handleMessage(ctx, u.Message)
	case u.CallbackQuery != nil:
		b.handleCallback(ctx, u.CallbackQuery)
	}
}

func (b *Bot) handleMessage(ctx context.Context, m *Message) {
	if m.From == nil || m.From.IsBot {
		return
	}
	isGroup := m.Chat.Type == "group" || m.Chat.Type == "supergroup"

	// Бота добавил в группу посторонний — сразу выходим.
	for _, nm := range m.NewChatMembers {
		if nm.ID == b.me.ID && !b.allowed(ctx, m) {
			log.Printf("added to chat %d by stranger %d — leaving", m.Chat.ID, m.From.ID)
			_ = b.tg.LeaveChat(ctx, m.Chat.ID)
			return
		}
	}

	text := m.Text
	if text == "" {
		text = m.Caption
	}
	if text == "" {
		return
	}

	if strings.HasPrefix(text, "/") {
		cmd, args, forMe := b.parseCommand(text)
		if !forMe {
			return
		}
		if cmd == "id" || (cmd == "start" && !b.allowed(ctx, m)) {
			b.cmdID(ctx, m)
			return
		}
		if !b.allowed(ctx, m) {
			b.rejectStranger(ctx, m, isGroup)
			return
		}
		switch cmd {
		case "start", "help":
			b.reply(ctx, m, b.helpText())
		case "models":
			b.cmdModels(ctx, m.Chat.ID, 0, 0)
		case "model":
			b.cmdModel(ctx, m, args)
		case "reset":
			s := b.session(m.Chat.ID)
			s.mu.Lock()
			s.history = nil
			s.mu.Unlock()
			b.reply(ctx, m, "🧹 Контекст очищен.")
		case "ask":
			b.ask(ctx, m, args)
		}
		return
	}

	// Обычный текст: в личке — всегда, в группе — только по @упоминанию или ответу на сообщение бота.
	mention := "@" + strings.ToLower(b.me.Username)
	mentioned := strings.Contains(strings.ToLower(text), mention)
	replyToBot := m.ReplyToMessage != nil && m.ReplyToMessage.From != nil && m.ReplyToMessage.From.ID == b.me.ID
	if isGroup && !mentioned && !replyToBot {
		return
	}
	if !b.allowed(ctx, m) {
		b.rejectStranger(ctx, m, isGroup)
		return
	}
	b.ask(ctx, m, removeMention(text, b.me.Username))
}

func (b *Bot) rejectStranger(ctx context.Context, m *Message, isGroup bool) {
	if isGroup {
		log.Printf("stranger %d used bot in chat %d — leaving", m.From.ID, m.Chat.ID)
		_ = b.tg.LeaveChat(ctx, m.Chat.ID)
		return
	}
	log.Printf("ignored private message from stranger %d (@%s)", m.From.ID, m.From.Username)
}

// parseCommand разбирает "/cmd@BotName args". forMe=false, если команда адресована другому боту.
func (b *Bot) parseCommand(text string) (cmd, args string, forMe bool) {
	head, args, _ := strings.Cut(text, " ")
	head = strings.TrimPrefix(head, "/")
	if i := strings.IndexAny(head, "\n"); i >= 0 {
		args = head[i+1:] + " " + args
		head = head[:i]
	}
	if name, target, ok := strings.Cut(head, "@"); ok {
		if !strings.EqualFold(target, b.me.Username) {
			return "", "", false
		}
		head = name
	}
	return strings.ToLower(head), strings.TrimSpace(args), true
}

func removeMention(text, username string) string {
	lower := strings.ToLower(text)
	mention := "@" + strings.ToLower(username)
	for {
		i := strings.Index(lower, mention)
		if i < 0 {
			break
		}
		text = text[:i] + text[i+len(mention):]
		lower = lower[:i] + lower[i+len(mention):]
	}
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(text), ",:"))
}

func displayName(u *User) string {
	if u == nil {
		return "кто-то"
	}
	n := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if n == "" {
		n = u.Username
	}
	return n
}

func (b *Bot) ask(ctx context.Context, m *Message, question string) {
	isGroup := m.Chat.Type != "private"

	// Если ответили на чужое сообщение — даём его модели как контекст.
	var quote string
	if r := m.ReplyToMessage; r != nil && (r.From == nil || r.From.ID != b.me.ID) {
		qt := r.Text
		if qt == "" {
			qt = r.Caption
		}
		if qt != "" {
			quote = fmt.Sprintf("[Сообщение, на которое ссылаются, от %s]:\n%s\n\n", displayName(r.From), qt)
		}
	}
	if question == "" {
		if quote == "" {
			b.reply(ctx, m, "Напиши вопрос после упоминания, например: @"+b.me.Username+" сколько варить гречку?")
			return
		}
		question = "Прокомментируй / ответь на это сообщение."
	}
	content := quote + question
	if isGroup {
		content = displayName(m.From) + ": " + content
	}

	s := b.session(m.Chat.ID)
	s.busy.Lock()
	defer s.busy.Unlock()

	stopTyping := b.keepTyping(ctx, m.Chat.ID)
	defer stopTyping()

	msgs := make([]ChatMsg, 0, len(s.history)+2)
	sys := b.cfg.SystemPrompt
	if isGroup {
		sys += "\nТы в групповом чате, перед репликами людей указано имя автора."
	}
	s.mu.Lock()
	model := s.model
	msgs = append(msgs, ChatMsg{Role: "system", Content: sys})
	msgs = append(msgs, s.history...)
	s.mu.Unlock()
	msgs = append(msgs, ChatMsg{Role: "user", Content: content})

	started := time.Now()
	defer func() {
		log.Printf("ask chat=%d user=%d model=%s took=%s", m.Chat.ID, m.From.ID, model, time.Since(started).Round(time.Millisecond))
	}()

	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	answer, err := b.or.Chat(reqCtx, model, msgs)
	var apiErr *APIError
	if err != nil && errors.As(err, &apiErr) && apiErr.Retryable() && model != freeRouterModel {
		log.Printf("model %s failed (%v), falling back to %s", model, err, freeRouterModel)
		answer, err = b.or.Chat(reqCtx, freeRouterModel, msgs)
		if err == nil {
			answer += "\n\nℹ️ " + model + " сейчас недоступна, ответила случайная бесплатная модель"
		}
	}
	if err != nil {
		log.Printf("chat %d: %v", m.Chat.ID, err)
		b.reply(ctx, m, "⚠️ Не получилось получить ответ: "+humanError(err))
		return
	}

	s.mu.Lock()
	s.history = append(s.history, ChatMsg{Role: "user", Content: content}, ChatMsg{Role: "assistant", Content: answer})
	if max := b.cfg.MaxHistory; len(s.history) > max {
		s.history = s.history[len(s.history)-max:]
		// история должна начинаться с реплики пользователя
		for len(s.history) > 0 && s.history[0].Role != "user" {
			s.history = s.history[1:]
		}
	}
	s.mu.Unlock()

	b.replyFormatted(ctx, m, answer)
}

func humanError(err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Status == 429:
			return "лимит бесплатных запросов (OpenRouter: ~20 в минуту, 50 в день без пополнения). Попробуй позже или другую модель: /models"
		case apiErr.Status == 401:
			return "неверный OPENROUTER_API_KEY"
		}
		return apiErr.Message
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "модель слишком долго думает, попробуй ещё раз или выбери другую: /models"
	}
	return "ошибка сети"
}

func (b *Bot) keepTyping(ctx context.Context, chatID int64) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(4 * time.Second)
		defer t.Stop()
		for {
			_ = b.tg.SendTyping(ctx, chatID)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return cancel
}

func (b *Bot) reply(ctx context.Context, m *Message, text string) {
	if _, err := b.tg.SendMessage(ctx, m.Chat.ID, text, SendOpts{ReplyTo: m.MessageID}); err != nil {
		log.Printf("send to %d: %v", m.Chat.ID, err)
	}
}

// replyFormatted отправляет ответ модели: Markdown -> Telegram HTML, длинные ответы режутся,
// а если Telegram не принял разметку — шлём кусок простым текстом.
func (b *Bot) replyFormatted(ctx context.Context, m *Message, answer string) {
	replyTo := m.MessageID
	for _, chunk := range splitMessage(answer, 3500) {
		_, err := b.tg.SendMessage(ctx, m.Chat.ID, markdownToHTML(chunk), SendOpts{ReplyTo: replyTo, ParseMode: "HTML"})
		if err != nil {
			_, err = b.tg.SendMessage(ctx, m.Chat.ID, chunk, SendOpts{ReplyTo: replyTo})
		}
		if err != nil {
			log.Printf("send to %d: %v", m.Chat.ID, err)
			return
		}
		replyTo = 0
	}
}

func (b *Bot) helpText() string {
	return `Привет! Я ИИ-помощник на бесплатных моделях OpenRouter.

В личке — просто пиши вопрос.
В группе — упомяни меня (@` + b.me.Username + ` вопрос), ответь на моё сообщение или используй /ask вопрос.
Если ответить на чужое сообщение и тегнуть меня — я увижу это сообщение как контекст.

/models — выбрать модель
/model — текущая модель
/reset — забыть разговор
/id — ID чата (для настройки доступа)`
}

func (b *Bot) cmdID(ctx context.Context, m *Message) {
	b.reply(ctx, m, fmt.Sprintf("chat id: %d\nyour user id: %d", m.Chat.ID, m.From.ID))
}

func (b *Bot) cmdModel(ctx context.Context, m *Message, args string) {
	s := b.session(m.Chat.ID)
	if args == "" {
		s.mu.Lock()
		cur := s.model
		s.mu.Unlock()
		b.reply(ctx, m, "Текущая модель: "+cur+"\nСменить: /models или /model <id>")
		return
	}
	s.mu.Lock()
	s.model = args
	s.mu.Unlock()
	b.reply(ctx, m, "✅ Модель: "+args)
}

func (b *Bot) cmdModels(ctx context.Context, chatID int64, editMsgID int64, page int) {
	models, ver, err := b.or.FreeModels(ctx)
	if err != nil {
		log.Printf("models: %v", err)
		_, _ = b.tg.SendMessage(ctx, chatID, "⚠️ Не удалось получить список моделей", SendOpts{})
		return
	}
	pages := (len(models) + modelsPerPage - 1) / modelsPerPage
	if page < 0 {
		page = 0
	}
	if page >= pages {
		page = pages - 1
	}

	s := b.session(chatID)
	s.mu.Lock()
	cur := s.model
	s.mu.Unlock()

	var kb InlineKeyboard
	for i := page * modelsPerPage; i < len(models) && i < (page+1)*modelsPerPage; i++ {
		label := models[i].Name
		if len([]rune(label)) > 45 {
			label = string([]rune(label)[:44]) + "…"
		}
		if models[i].ID == cur {
			label = "✅ " + label
		}
		kb.InlineKeyboard = append(kb.InlineKeyboard, []InlineButton{{Text: label, CallbackData: fmt.Sprintf("m:%d:%d", ver, i)}})
	}
	var nav []InlineButton
	if page > 0 {
		nav = append(nav, InlineButton{Text: "◀️", CallbackData: fmt.Sprintf("p:%d:%d", ver, page-1)})
	}
	if page < pages-1 {
		nav = append(nav, InlineButton{Text: "▶️", CallbackData: fmt.Sprintf("p:%d:%d", ver, page+1)})
	}
	if len(nav) > 0 {
		kb.InlineKeyboard = append(kb.InlineKeyboard, nav)
	}

	text := fmt.Sprintf("Бесплатные модели (%d), стр. %d/%d\nТекущая: %s", len(models), page+1, pages, cur)
	if editMsgID != 0 {
		_ = b.tg.EditMessageText(ctx, chatID, editMsgID, text, &kb)
		return
	}
	_, _ = b.tg.SendMessage(ctx, chatID, text, SendOpts{Markup: &kb})
}

func (b *Bot) handleCallback(ctx context.Context, q *CallbackQuery) {
	if q.Message == nil {
		return
	}
	m := &Message{From: &q.From, Chat: q.Message.Chat}
	if !b.allowed(ctx, m) {
		_ = b.tg.AnswerCallback(ctx, q.ID, "Нет доступа")
		return
	}
	parts := strings.Split(q.Data, ":")
	if len(parts) != 3 {
		_ = b.tg.AnswerCallback(ctx, q.ID, "")
		return
	}
	ver, _ := strconv.ParseInt(parts[1], 10, 64)
	n, _ := strconv.Atoi(parts[2])
	models, curVer, err := b.or.FreeModels(ctx)
	if err != nil || ver != curVer {
		_ = b.tg.AnswerCallback(ctx, q.ID, "Список устарел, открой /models заново")
		return
	}

	switch parts[0] {
	case "p":
		_ = b.tg.AnswerCallback(ctx, q.ID, "")
		b.cmdModels(ctx, q.Message.Chat.ID, q.Message.MessageID, n)
	case "m":
		if n < 0 || n >= len(models) {
			_ = b.tg.AnswerCallback(ctx, q.ID, "Нет такой модели")
			return
		}
		s := b.session(q.Message.Chat.ID)
		s.mu.Lock()
		s.model = models[n].ID
		s.mu.Unlock()
		_ = b.tg.AnswerCallback(ctx, q.ID, "Выбрано: "+models[n].Name)
		b.cmdModels(ctx, q.Message.Chat.ID, q.Message.MessageID, n/modelsPerPage)
	}
}
