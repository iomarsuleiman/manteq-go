package manteq

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

// BillingSubject is who pays: a user or an organization from your auth
// provider, keyed by the provider's stable id. Build it only from an identity
// the provider verified on the server, never from client input.
type BillingSubject struct {
	Kind  string // "user" or "organization"
	ID    string
	Email string
	Name  string // empty sends no name
}

// SeatSync lists the subscriptions a SyncSeat call changed and those it skipped
// because they have no seats.
type SeatSync struct {
	Changed []string `json:"changed"`
	Skipped []string `json:"skipped"`
}

// Billing runs the provider-neutral billing contract shared by every Manteq SDK.
type Billing struct {
	client *Client
	// Reference turns a subject into the customer's external reference.
	Reference func(kind, id string) string
}

// DefaultReference is the user id, or "org:" and the organization id.
func DefaultReference(kind, id string) string {
	if kind == "organization" {
		return "org:" + id
	}
	return id
}

func NewBilling(c *Client) *Billing {
	return &Billing{client: c, Reference: DefaultReference}
}

var liveStatuses = map[string]bool{"active": true, "trialing": true, "past_due": true}

func checkSubject(s BillingSubject) error {
	if (s.Kind != "user" && s.Kind != "organization") || strings.TrimSpace(s.ID) == "" || !strings.Contains(s.Email, "@") {
		return errors.New("a billing subject needs a kind, a provider id and an email")
	}
	return nil
}

func nameOrNil(name string) any {
	if name == "" {
		return nil
	}
	return name
}

func apiStatus(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

func (b *Billing) ref(s BillingSubject) string { return b.Reference(s.Kind, s.ID) }

// EnsureCustomer creates the customer for the subject, or returns the one that has its reference.
func (b *Billing) EnsureCustomer(ctx context.Context, s BillingSubject) (map[string]any, error) {
	if err := checkSubject(s); err != nil {
		return nil, err
	}
	ref := b.ref(s)
	return b.client.PostCustomers(ctx, map[string]any{"external_reference": ref, "email": s.Email, "name": nameOrNil(s.Name)}, WithIdempotencyKey("customer:"+ref+":"+s.Email))
}

// SyncProfile pushes a profile change from the auth provider, creating the customer if needed.
func (b *Billing) SyncProfile(ctx context.Context, s BillingSubject) (map[string]any, error) {
	if err := checkSubject(s); err != nil {
		return nil, err
	}
	out, err := b.client.PostCustomersById(ctx, b.ref(s), map[string]any{"email": s.Email, "name": nameOrNil(s.Name)})
	if apiStatus(err) == 404 {
		return b.EnsureCustomer(ctx, s)
	}
	return out, err
}

// Checkout starts hosted checkout. Grant access from verified webhooks or Can, never the success redirect.
func (b *Billing) Checkout(ctx context.Context, s BillingSubject, params map[string]any) (map[string]any, error) {
	customer, err := b.EnsureCustomer(ctx, s)
	if err != nil {
		return nil, err
	}
	body := map[string]any{}
	for k, v := range params {
		body[k] = v
	}
	body["customer_email"] = customer["email"]
	body["customer_reference"] = b.ref(s)
	return b.client.PostCheckouts(ctx, body)
}

func (b *Billing) Portal(ctx context.Context, s BillingSubject, returnURL string) (map[string]any, error) {
	customer, err := b.EnsureCustomer(ctx, s)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"customer_id": customer["id"]}
	if returnURL != "" {
		body["return_url"] = returnURL
	}
	return b.client.PostCustomerPortalSessions(ctx, body)
}

func (b *Billing) Subscriptions(ctx context.Context, s BillingSubject, limit int) (map[string]any, error) {
	customer, err := b.EnsureCustomer(ctx, s)
	if err != nil {
		return nil, err
	}
	query := map[string]string{"customer_id": str(customer["id"])}
	if limit > 0 {
		query["limit"] = strconv.Itoa(limit)
	}
	return b.client.GetSubscriptions(ctx, query)
}

func (b *Billing) Entitlements(ctx context.Context, s BillingSubject) (map[string]any, error) {
	return b.client.GetCustomersByIdEntitlements(ctx, b.ref(s))
}

// Can is true only when Manteq confirms access. Errors and outages deny.
func (b *Billing) Can(ctx context.Context, s BillingSubject, feature string) bool {
	out, err := b.client.PostEntitlementsCheck(ctx, map[string]any{"customer_reference": b.ref(s), "feature": feature})
	if err != nil {
		return false
	}
	allowed, _ := out["allowed"].(bool)
	return allowed
}

// RecordUsage records usage once per event id. Reuse the same id on retries.
func (b *Billing) RecordUsage(ctx context.Context, s BillingSubject, meter string, quantity float64, eventID string) (map[string]any, error) {
	customer, err := b.EnsureCustomer(ctx, s)
	if err != nil {
		return nil, err
	}
	scoped := str(customer["id"]) + ":" + eventID
	event := map[string]any{"meter": meter, "event_id": scoped, "customer_id": customer["id"], "quantity": quantity}
	return b.client.PostMeterEvents(ctx, map[string]any{"events": []any{event}}, WithIdempotencyKey("usage:"+scoped))
}

// SyncSeat adds or releases a member's seat on the organization's live
// subscriptions that have seats. Safe to repeat. Pass the provider's member id.
func (b *Billing) SyncSeat(ctx context.Context, org BillingSubject, member, action string) (SeatSync, error) {
	result := SeatSync{Changed: []string{}, Skipped: []string{}}
	if strings.TrimSpace(member) == "" {
		return result, errors.New("a seat needs the member's provider id")
	}
	if action != "add" && action != "remove" {
		return result, errors.New("action must be add or remove")
	}
	customer, err := b.client.GetCustomersById(ctx, b.ref(org))
	if apiStatus(err) == 404 {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	subs, err := b.client.GetSubscriptions(ctx, map[string]string{"customer_id": str(customer["id"]), "limit": "100"})
	if err != nil {
		return result, err
	}
	who := strings.ToLower(strings.TrimSpace(member)) // the API stores assignees trimmed and lowercased
	data, _ := subs["data"].([]any)
	for _, raw := range data {
		sub, _ := raw.(map[string]any)
		id := str(sub["id"])
		if !liveStatuses[str(sub["status"])] {
			continue
		}
		seats, err := b.client.GetSubscriptionsByIdSeats(ctx, id, map[string]string{"assignee": member})
		if st := apiStatus(err); st == 400 || st == 404 || st == 409 {
			result.Skipped = append(result.Skipped, id)
			continue
		}
		if err != nil {
			return result, err
		}
		if limit, _ := seats["limit"].(float64); limit == 0 {
			result.Skipped = append(result.Skipped, id)
			continue
		}
		var held []string
		list, _ := seats["data"].([]any)
		for _, s := range list {
			seat, _ := s.(map[string]any)
			if str(seat["assignee"]) == who && seat["released_at"] == nil {
				held = append(held, str(seat["id"]))
			}
		}
		if action == "add" && len(held) == 0 {
			if _, err := b.client.PostSubscriptionsByIdSeats(ctx, id, map[string]any{"assignee": member}, WithIdempotencyKey("seat:"+id+":"+member+":add")); err != nil {
				return result, err
			}
			result.Changed = append(result.Changed, id)
		}
		if action == "remove" && len(held) > 0 {
			for _, seatID := range held {
				if _, err := b.client.DeleteSubscriptionsByIdSeatsBySeatId(ctx, id, seatID); err != nil {
					return result, err
				}
			}
			result.Changed = append(result.Changed, id)
		}
	}
	return result, nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
