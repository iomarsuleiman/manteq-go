# Manteq Go SDK (`manteq-go`)

Official server-side Go SDK for **Manteq by Wareed** (`https://manteq.wareed.io`).

## Install

```bash
go get github.com/iomarsuleiman/manteq-go@v0.1.0
```

## Quickstart

See `examples/subscription_and_webhook.go`.

## Idempotency for refunds and financial writes

Each `POST` call reuses one `Idempotency-Key` across its internal retries, **but a separate invocation or restarted worker generates a new key unless you pass your own durable key**. Always persist and supply a caller-owned `Idempotency-Key` (for example `refund:<local-id>` or `credit:<local-id>`) for refunds, credit grants, and checkout creation so recovery retries never create duplicate financial operations.

## Egyptian product tax classifications

Pass `tax_category` when creating products or ad-hoc checkouts: `digital_services` (14%), `software` (14%), `education` (14%), `special_rate` (5% schedule rate), `zero_rated` (0%, admin approval required in live), or `exempt` (0%, admin approval required in live). Organizations can request optional tax exemption in Account Review while continuing to operate under standard VAT until manually approved.
