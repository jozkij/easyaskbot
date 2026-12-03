package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const openRouterBase = "https://openrouter.ai/api/v1"

type ChatMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ModelInfo struct {
	ID   string
	Name string
}

type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("openrouter %d: %s", e.Status, e.Message) }

// Retryable — ошибки, при которых имеет смысл переключиться на другую бесплатную модель:
// лимиты, модель недоступна/удалена, проблемы у провайдера.
func (e *APIError) Retryable() bool {
	return e.Status == 429 || e.Status == 404 || e.Status == 400 && strings.Contains(strings.ToLower(e.Message), "model") || e.Status >= 500
}

type OpenRouter struct {
	key  string
	http *http.Client

	mu        sync.Mutex
	models    []ModelInfo
	modelsVer int64
	fetchedAt time.Time
}

func NewOpenRouter(key string) *OpenRouter {
	return &OpenRouter{key: key, http: &http.Client{Timeout: 120 * time.Second}}
}

func (o *OpenRouter) Chat(ctx context.Context, model string, msgs []ChatMsg) (string, error) {
	body, _ := json.Marshal(map[string]any{"model": model, "messages": msgs})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, openRouterBase+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+o.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Title", "free-ai-tgbot")

	resp, err := o.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	var r struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &r)

	if resp.StatusCode != http.StatusOK || r.Error != nil {
		msg := strings.TrimSpace(string(raw))
		status := resp.StatusCode
		if r.Error != nil {
			msg = r.Error.Message
			if c, ok := r.Error.Code.(float64); ok && status == http.StatusOK {
				status = int(c)
			}
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return "", &APIError{Status: status, Message: msg}
	}
	if len(r.Choices) == 0 || strings.TrimSpace(r.Choices[0].Message.Content) == "" {
		return "", &APIError{Status: 502, Message: "empty response from model"}
	}
	return strings.TrimSpace(r.Choices[0].Message.Content), nil
}

// FreeModels возвращает список бесплатных моделей (кэш на час) и версию списка,
// чтобы кнопки со старым списком не выбрали не ту модель.
func (o *OpenRouter) FreeModels(ctx context.Context) ([]ModelInfo, int64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.models != nil && time.Since(o.fetchedAt) < time.Hour {
		return o.models, o.modelsVer, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openRouterBase+"/models", nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := o.http.Do(req)
	if err != nil {
		if o.models != nil {
			return o.models, o.modelsVer, nil
		}
		return nil, 0, err
	}
	defer resp.Body.Close()

	var r struct {
		Data []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			Architecture struct {
				OutputModalities []string `json:"output_modalities"`
			} `json:"architecture"`
			Pricing struct {
				Prompt     string `json:"prompt"`
				Completion string `json:"completion"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		if o.models != nil {
			return o.models, o.modelsVer, nil
		}
		return nil, 0, err
	}

	list := []ModelInfo{{ID: freeRouterModel, Name: "🎲 Auto: любая свободная бесплатная"}}
	for _, m := range r.Data {
		if m.ID == freeRouterModel {
			continue
		}
		free := strings.HasSuffix(m.ID, ":free") || (m.Pricing.Prompt == "0" && m.Pricing.Completion == "0")
		if !free || !slices.Equal(m.Architecture.OutputModalities, []string{"text"}) { // только чат-модели, без генерации картинок/аудио
			continue
		}
		name := strings.TrimSuffix(m.Name, " (free)")
		if name == "" {
			name = m.ID
		}
		list = append(list, ModelInfo{ID: m.ID, Name: name})
	}
	sort.SliceStable(list[1:], func(i, j int) bool { return list[i+1].Name < list[j+1].Name })

	o.models = list
	o.modelsVer = time.Now().Unix()
	o.fetchedAt = time.Now()
	return o.models, o.modelsVer, nil
}
