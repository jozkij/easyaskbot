package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// Минимальный клиент Telegram Bot API на stdlib — без внешних зависимостей.

type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name,omitempty"`
	Username  string `json:"username,omitempty"`
}

type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"` // private, group, supergroup, channel
}

type Message struct {
	MessageID      int64    `json:"message_id"`
	From           *User    `json:"from,omitempty"`
	Chat           Chat     `json:"chat"`
	Text           string   `json:"text,omitempty"`
	Caption        string   `json:"caption,omitempty"`
	ReplyToMessage *Message `json:"reply_to_message,omitempty"`
	NewChatMembers []User   `json:"new_chat_members,omitempty"`
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message,omitempty"`
	Data    string   `json:"data,omitempty"`
}

type InlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}

type InlineKeyboard struct {
	InlineKeyboard [][]InlineButton `json:"inline_keyboard"`
}

type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

type TGError struct {
	Code        int
	Description string
}

func (e *TGError) Error() string { return fmt.Sprintf("telegram %d: %s", e.Code, e.Description) }

type Telegram struct {
	base string
	http *http.Client
}

func NewTelegram(token string) *Telegram {
	return &Telegram{
		base: "https://api.telegram.org/bot" + token + "/",
		http: &http.Client{Timeout: 70 * time.Second},
	}
}

func (t *Telegram) call(ctx context.Context, method string, params any, out any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.http.Do(req)
	if err != nil {
		// не логируем err как есть: в URL лежит токен
		return fmt.Errorf("telegram %s: request failed", method)
	}
	defer resp.Body.Close()

	var r struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return fmt.Errorf("telegram %s: decode: %w", method, err)
	}
	if !r.OK {
		return &TGError{Code: r.ErrorCode, Description: r.Description}
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

func (t *Telegram) GetMe(ctx context.Context) (*User, error) {
	var u User
	return &u, t.call(ctx, "getMe", struct{}{}, &u)
}

func (t *Telegram) GetUpdates(ctx context.Context, offset int64) ([]Update, error) {
	var ups []Update
	err := t.call(ctx, "getUpdates", map[string]any{
		"offset":          offset,
		"timeout":         50,
		"allowed_updates": []string{"message", "callback_query"},
	}, &ups)
	return ups, err
}

type SendOpts struct {
	ReplyTo   int64
	ParseMode string
	Markup    *InlineKeyboard
}

func (t *Telegram) SendMessage(ctx context.Context, chatID int64, text string, o SendOpts) (*Message, error) {
	p := map[string]any{
		"chat_id":              chatID,
		"text":                 text,
		"link_preview_options": map[string]bool{"is_disabled": true},
	}
	if o.ReplyTo != 0 {
		p["reply_parameters"] = map[string]any{"message_id": o.ReplyTo, "allow_sending_without_reply": true}
	}
	if o.ParseMode != "" {
		p["parse_mode"] = o.ParseMode
	}
	if o.Markup != nil {
		p["reply_markup"] = o.Markup
	}
	var m Message
	return &m, t.call(ctx, "sendMessage", p, &m)
}

func (t *Telegram) EditMessageText(ctx context.Context, chatID, msgID int64, text string, markup *InlineKeyboard) error {
	p := map[string]any{"chat_id": chatID, "message_id": msgID, "text": text}
	if markup != nil {
		p["reply_markup"] = markup
	}
	return t.call(ctx, "editMessageText", p, nil)
}

func (t *Telegram) AnswerCallback(ctx context.Context, id, text string) error {
	return t.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": id, "text": text}, nil)
}

func (t *Telegram) SendTyping(ctx context.Context, chatID int64) error {
	return t.call(ctx, "sendChatAction", map[string]any{"chat_id": chatID, "action": "typing"}, nil)
}

func (t *Telegram) SetWebhook(ctx context.Context, url, secret string) error {
	p := map[string]any{
		"url":                  url,
		"allowed_updates":      []string{"message", "callback_query"},
		"drop_pending_updates": false,
	}
	if secret != "" {
		p["secret_token"] = secret
	}
	return t.call(ctx, "setWebhook", p, nil)
}

func (t *Telegram) DeleteWebhook(ctx context.Context) error {
	return t.call(ctx, "deleteWebhook", map[string]any{}, nil)
}

func (t *Telegram) SetMyCommands(ctx context.Context, cmds []BotCommand) error {
	return t.call(ctx, "setMyCommands", map[string]any{"commands": cmds}, nil)
}

func (t *Telegram) LeaveChat(ctx context.Context, chatID int64) error {
	return t.call(ctx, "leaveChat", map[string]any{"chat_id": chatID}, nil)
}

// GetChatMemberStatus: creator, administrator, member, restricted, left, kicked.
func (t *Telegram) GetChatMemberStatus(ctx context.Context, chatID, userID int64) (string, error) {
	var r struct {
		Status string `json:"status"`
	}
	err := t.call(ctx, "getChatMember", map[string]any{"chat_id": chatID, "user_id": userID}, &r)
	return r.Status, err
}
