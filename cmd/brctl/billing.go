package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
)

// Billing: balance and spending, top-ups by bank transfer, and the
// automatic top-up / spending-alert settings. Money amounts on the API
// are in minor units (kobo for naira); topup create takes major units.

type topUp struct {
	ID          string `json:"id"`
	Reference   string `json:"reference"`
	Status      string `json:"status"`
	Currency    string `json:"currency"`
	AmountMinor int64  `json:"amountMinor"`
	TotalMinor  int64  `json:"totalMinor"`
	Invoice     string `json:"invoice"`
	CreatedAt   string `json:"createdAt"`
	PaidAt      string `json:"paidAt"`
	PaidVia     string `json:"paidVia"`
}

func (a *app) billingCmd(args []string) error {
	sub := "show"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	base := "/api/v1/teams/" + url.PathEscape(slug) + "/billing"
	switch sub {
	case "show", "get":
		return a.getPrint(base)
	case "daily":
		fs := newFlags("billing daily")
		month := fs.String("month", "", "month, YYYY-MM (default: this month)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		path := base + "/daily"
		if *month != "" {
			path += "?month=" + url.QueryEscape(*month)
		}
		return a.getPrint(path)
	case "country":
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return usageErr("usage: brctl billing country CODE (e.g. NG)")
		}
		var out any
		if err := a.c.do("PUT", "/api/v1/teams/"+url.PathEscape(slug)+"/billing-country", map[string]string{"billingCountry": args[0]}, &out); err != nil {
			return err
		}
		return a.done(out, "Billing country for %s is now %s", slug, args[0])
	case "auto-topup":
		fs := newFlags("billing auto-topup")
		enabled := fs.Bool("enabled", false, "turn automatic top-ups on")
		below := fs.Int64("below-minor", 0, "top up when the balance falls below this (minor units)")
		amount := fs.Int64("amount-minor", 0, "amount to top up by (minor units)")
		monthLimit := fs.Int64("month-limit-minor", 0, "maximum automatic top-ups per month (minor units)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		body := map[string]any{"enabled": *enabled, "belowMinor": *below, "amountMinor": *amount, "monthLimitMinor": *monthLimit}
		var out any
		if err := a.c.do("PUT", base+"/auto-top-up", body, &out); err != nil {
			return err
		}
		return a.done(out, "Automatic top-up updated for %s", slug)
	case "spending-alerts":
		fs := newFlags("billing spending-alerts")
		below := fs.Int64("balance-below-minor", -1, "alert when the balance falls below this (minor units)")
		spend := fs.Int64("month-spend-minor", -1, "alert when this month's spend reaches this (minor units)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		body := map[string]any{}
		if *below >= 0 {
			body["balanceBelowMinor"] = *below
		}
		if *spend >= 0 {
			body["monthSpendMinor"] = *spend
		}
		var out any
		if err := a.c.do("PUT", base+"/spending-alerts", body, &out); err != nil {
			return err
		}
		return a.done(out, "Spending alerts updated for %s", slug)
	}
	return usageErr("unknown billing command %q: show, daily, country, auto-topup or spending-alerts", sub)
}

// findTopUp resolves an id-or-reference: directly by id if the typed
// object comes back, else by searching the billing summary's top-ups.
func (a *app) findTopUp(slug, idOrRef string) (topUp, error) {
	var one topUp
	if err := a.c.do("GET", "/api/v1/teams/"+url.PathEscape(slug)+"/top-ups/"+url.PathEscape(idOrRef), nil, &one); err == nil && one.ID != "" {
		return one, nil
	}
	var billing any
	if err := a.c.do("GET", "/api/v1/teams/"+url.PathEscape(slug)+"/billing", nil, &billing); err != nil {
		return topUp{}, err
	}
	found, ok := findInAny(billing, func(m map[string]any) bool {
		return m["id"] == idOrRef || m["reference"] == idOrRef
	})
	if !ok {
		return topUp{}, notFoundErr("brctl billing show lists the team's recent top-ups", "no top-up %q", idOrRef)
	}
	b, _ := json.Marshal(found)
	var t topUp
	_ = json.Unmarshal(b, &t)
	if t.ID == "" {
		if id, _ := found["id"].(string); id != "" {
			t.ID = id
		}
	}
	return t, nil
}

func findInAny(v any, match func(map[string]any) bool) (map[string]any, bool) {
	switch t := v.(type) {
	case map[string]any:
		if match(t) {
			return t, true
		}
		for _, x := range t {
			if found, ok := findInAny(x, match); ok {
				return found, true
			}
		}
	case []any:
		for _, x := range t {
			if found, ok := findInAny(x, match); ok {
				return found, true
			}
		}
	}
	return nil, false
}

func (a *app) topupCmd(args []string) error {
	if len(args) == 0 {
		return usageErr("usage: brctl topup create AMOUNT [--currency NGN] | show REF | cancel REF | pay REF [--save-card] | check REF [--save-card]")
	}
	sub, args := args[0], args[1:]
	slug, err := a.teamSlug()
	if err != nil {
		return err
	}
	base := "/api/v1/teams/" + url.PathEscape(slug) + "/top-ups"
	switch sub {
	case "create":
		vals, _, pos, err := splitFlags(args, map[string]bool{"currency": true}, nil)
		if err != nil {
			return err
		}
		if len(pos) == 0 {
			return usageErr("usage: brctl topup create AMOUNT [--currency NGN]   (major units, e.g. 10000)")
		}
		major, err := strconv.ParseFloat(pos[0], 64)
		if err != nil || major <= 0 {
			return usageErr("amount must be a positive number, got %q", pos[0])
		}
		body := map[string]any{"amountMinor": int64(math.Round(major * 100))}
		if vals["currency"] != "" {
			body["currency"] = vals["currency"]
		}
		var t topUp
		if err := a.c.do("POST", base, body, &t); err != nil {
			return err
		}
		if a.json {
			return a.printJSON(t)
		}
		fmt.Fprintf(a.out, "Top-up %s requested: %d minor units of %s, status %s\n", t.Reference, t.TotalMinor, t.Currency, t.Status)
		fmt.Fprintln(a.out, "The pro-forma invoice with the bank details is in the console under Billing (and emailed to the owners).")
		return nil
	case "show", "get", "cancel", "pay", "check":
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			return usageErr("usage: brctl topup %s REFERENCE", sub)
		}
		fs := newFlags("topup " + sub)
		saveCard := fs.Bool("save-card", false, "save the payment method for auto top-up")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		t, err := a.findTopUp(slug, args[0])
		if err != nil {
			return err
		}
		switch sub {
		case "show", "get":
			if a.json {
				return a.printJSON(t)
			}
			fmt.Fprintf(a.out, "%s\n  status    %s\n  amount    %d %s (total %d)\n  created   %s\n", t.Reference, t.Status, t.AmountMinor, t.Currency, t.TotalMinor, t.CreatedAt)
			if t.Invoice != "" {
				fmt.Fprintf(a.out, "  invoice   %s\n", t.Invoice)
			}
			return nil
		case "cancel":
			if err := a.confirm(args, "Cancel top-up "+t.Reference+"?", ""); err != nil {
				return err
			}
			var out any
			if err := a.c.do("DELETE", base+"/"+t.ID, nil, &out); err != nil {
				return err
			}
			return a.done(out, "Top-up %s cancelled", t.Reference)
		case "pay", "check":
			var out any
			path := base + "/" + t.ID + "/pay"
			if sub == "check" {
				path += "/check"
			}
			if err := a.c.do("POST", path, map[string]any{"saveCard": *saveCard}, &out); err != nil {
				return err
			}
			return a.printAny(out)
		}
	}
	return usageErr("unknown topup command %q: create, show, cancel, pay or check", sub)
}
