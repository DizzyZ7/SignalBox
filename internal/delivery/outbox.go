package delivery

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/DizzyZ7/SignalBox/internal/domain"
)

// PlanDeliveries prepares all configured channels without performing I/O.
// Render the template using the inserted event's database timestamp and ID.
func (n *TelegramNotifier) PlanDeliveries(event domain.Event, source domain.Source) ([]domain.PlannedDelivery, error) {
	if n == nil || n.store == nil {
		return nil, nil
	}
	maxAttempts := n.maxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 8
	}
	var plan []domain.PlannedDelivery
	if n.canTelegramNotify(source) {
		chatID := n.chatIDFor(source)
		text := formatTelegramMessage(event, source)
		fallback := false
		if source.TelegramTemplate != nil && strings.TrimSpace(*source.TelegramTemplate) != "" {
			rendered, err := RenderTelegramTemplate(*source.TelegramTemplate, event, source)
			if err != nil {
				fallback = true
			} else if strings.TrimSpace(rendered) != "" {
				text = rendered
			}
		}
		body, err := json.Marshal(map[string]any{"chat_id": chatID, "text": text, "parse_mode": "HTML", "disable_web_page_preview": true})
		if err != nil {
			return nil, err
		}
		plan = append(plan, domain.PlannedDelivery{Channel: "telegram", Destination: chatID, Payload: body, MaxAttempts: maxAttempts, TemplateFallback: fallback})
	}
	if n.canHTTPForward(source) {
		job, err := NewHTTPForwardProvider().BuildJobPayload(context.Background(), event, source)
		if err != nil {
			return nil, err
		}
		plan = append(plan, domain.PlannedDelivery{Channel: job.Channel, Destination: job.Destination, Payload: job.Payload, MaxAttempts: maxAttempts})
	}
	return plan, nil
}
