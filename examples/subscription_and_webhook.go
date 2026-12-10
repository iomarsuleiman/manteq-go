package main

import (
	"context"
	"fmt"
	"os"
	"time"

	manteq "github.com/iomarsuleiman/manteq-go"
)

func main() {
	client, err := manteq.New(os.Getenv("MANTEQ_API_KEY"))
	if err != nil {
		panic(err)
	}
	ctx := context.Background()
	checkout, err := client.PostCheckouts(ctx, map[string]any{
		"mode":        "subscription",
		"amount":      19900,
		"currency":    "EGP",
		"description": "Pro monthly plan",
		"recurring":   map[string]any{"interval": "month", "interval_count": 1},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println("Checkout URL:", checkout["url"])
	valid := manteq.VerifyWebhook([]byte(`{"type":"subscription.activated"}`), "msg_1", fmt.Sprint(time.Now().Unix()), "v1,sig", os.Getenv("MANTEQ_WEBHOOK_SECRET"), time.Now())
	fmt.Println("Webhook valid:", valid)
}
