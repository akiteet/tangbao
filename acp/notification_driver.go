package acp

import (
	"context"
	"encoding/json"
)

// NotificationDriver orders mode replies after their preceding notification
// callbacks. Install HandleNotification before starting the client, then assign
// Client before issuing requests. The barrier is local and never written to ACP.
type NotificationDriver struct {
	*Client
	handle func(Notification)
}

func NewNotificationDriver(handle func(Notification)) *NotificationDriver {
	return &NotificationDriver{handle: handle}
}

func (d *NotificationDriver) HandleNotification(notification Notification) {
	d.handle(notification)
}

func (d *NotificationDriver) SetMode(ctx context.Context, sessionID, modeID string) (json.RawMessage, error) {
	raw, err := d.Client.SetMode(ctx, sessionID, modeID)
	// Wait independently of the RPC deadline: even after an error or transport
	// shutdown, an already-running callback must finish before host rollback.
	d.waitNotifications()
	return raw, err
}

func (d *NotificationDriver) SetModel(ctx context.Context, sessionID, modelID string) (json.RawMessage, error) {
	raw, err := d.Client.SetModel(ctx, sessionID, modelID)
	d.waitNotifications()
	return raw, err
}

func (d *NotificationDriver) SetConfigOption(ctx context.Context, sessionID, configID string, value any) (json.RawMessage, error) {
	raw, err := d.Client.SetConfigOption(ctx, sessionID, configID, value)
	d.waitNotifications()
	return raw, err
}

func (d *NotificationDriver) NewSessionWith(ctx context.Context, cwd string, extra map[string]any) (json.RawMessage, error) {
	raw, err := d.Client.NewSessionWith(ctx, cwd, extra)
	d.waitNotifications()
	return raw, err
}

func (d *NotificationDriver) LoadSessionWith(ctx context.Context, sessionID, cwd string) (json.RawMessage, error) {
	raw, err := d.Client.LoadSessionWith(ctx, sessionID, cwd)
	d.waitNotifications()
	return raw, err
}

func (d *NotificationDriver) Prompt(ctx context.Context, sessionID string, blocks []PromptBlock) (json.RawMessage, error) {
	raw, err := d.Client.Prompt(ctx, sessionID, blocks)
	if waitErr := d.waitPromptNotifications(); waitErr != nil && err == nil {
		err = waitErr
	}
	return raw, err
}
