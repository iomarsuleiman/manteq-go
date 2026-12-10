// Runs the billing contract against a Manteq sandbox: go run ./internal/billingcontract <base-url>
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	manteq "github.com/iomarsuleiman/manteq-go"
)

func must[T any](v T, err error) T {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return v
}

func main() {
	ctx := context.Background()
	m := must(manteq.New("mq_test_go", manteq.WithBaseURL(os.Args[1]), manteq.WithMaxRetries(0)))
	billing := manteq.NewBilling(m)
	pay := map[string]any{"customer_name": "Mona", "buyer_terms_accepted": true, "card_number": "4242424242424242"}
	mona := manteq.BillingSubject{Kind: "user", ID: "go_user_1", Email: "mona@example.com", Name: "Mona"}
	out := map[string]any{"before": billing.Can(ctx, mona, "exports")}
	checkout := must(billing.Checkout(ctx, mona, map[string]any{"price_id": "price_pro"}))
	pay["customer_email"] = "mona@example.com"
	out["paid"] = must(m.PostCheckoutsByIdPay(ctx, checkout["id"].(string), pay))["status"]
	out["after"] = billing.Can(ctx, mona, "exports")
	out["customer"] = must(billing.EnsureCustomer(ctx, mona))
	must(billing.RecordUsage(ctx, mona, "api_calls", 2, "req_1"))
	must(billing.RecordUsage(ctx, mona, "api_calls", 2, "req_1"))
	out["portal"] = must(billing.Portal(ctx, mona, ""))["url"]
	mona.Name = "Mona Adel"
	out["renamed"] = must(billing.SyncProfile(ctx, mona))["name"]
	out["unknown_org_seat"] = must(billing.SyncSeat(ctx, manteq.BillingSubject{Kind: "organization", ID: "org_none", Email: "o@example.com"}, "go_user_2", "add"))

	acme := manteq.BillingSubject{Kind: "organization", ID: "go_org_1", Email: "billing@acme.example", Name: "Acme"}
	team := must(billing.Checkout(ctx, acme, map[string]any{"price_id": "price_team", "quantity": 1}))
	pay["customer_email"] = acme.Email
	must(m.PostCheckoutsByIdPay(ctx, team["id"].(string), pay))
	statuses := []any{}
	for _, s := range must(billing.Subscriptions(ctx, acme, 0))["data"].([]any) {
		statuses = append(statuses, s.(map[string]any)["status"])
	}
	out["team_subscriptions"] = statuses
	out["seat_add"] = must(billing.SyncSeat(ctx, acme, "Go_User_2", "add"))
	out["seat_repeat"] = must(billing.SyncSeat(ctx, acme, "go_user_2", "add"))
	out["seat_remove"] = must(billing.SyncSeat(ctx, acme, "go_user_2", "remove"))
	must(0, json.NewEncoder(os.Stdout).Encode(out))
}
