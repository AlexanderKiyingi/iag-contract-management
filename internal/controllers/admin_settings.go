package controllers

import (
	"net/http"
	"os"
	"strings"

	"github.com/alvor-technologies/iag-platform-go/settings"

	"github.com/alvor-technologies/iag-contract-management/internal/config"
	"github.com/alvor-technologies/iag-contract-management/internal/events"
	"github.com/alvor-technologies/iag-contract-management/internal/jobs"
)

// hiddenSettings are variables this service reads that IAG Admin does not
// list: secrets it must never show and platform plumbing (ports, audiences,
// timeouts, notification templates, seeds) nobody should change from a
// settings page. admin_settings_test.go fails when the code reads a variable
// that is in neither list.
var hiddenSettings = []string{
	"ENVIRONMENT", "APP_ENV", "SERVICE_NAME", "PORT", "LOG_LEVEL", "LOG_FORMAT", "TRUSTED_PROXIES",
	"DATABASE_URL", "REDIS_URL", "SEED_ON_STARTUP",
	"READ_TIMEOUT_SECONDS", "WRITE_TIMEOUT_SECONDS", "SHUTDOWN_TIMEOUT_SECONDS",
	"DB_POOLER_MODE", "DB_MAX_CONNS", "DB_MIN_CONNS", "DB_MAX_CONN_LIFETIME", "DB_MAX_CONN_IDLE_TIME",
	"DB_CONNECT_TIMEOUT", "DB_QUERY_EXEC_MODE",
	"JWT_ISSUER", "JWKS_URL", "AUDIENCE", "AUTH_TOKEN_URL",
	"SERVICE_CLIENT_ID", "SERVICE_CLIENT_SECRET",
	"S3_ACCESS_KEY_ID", "S3_SECRET_ACCESS_KEY",
	"TEMPLATE_CONTRACTS_ASSISTANCE", "TEMPLATE_CONTRACTS_MILESTONE_DUE",
}

// SettingsRegistry describes Contract Management's settings for IAG Admin
// (GET /v1/admin/settings).
func SettingsRegistry(c config.Config) *settings.Registry {
	return settings.New("iag-contract-management",
		// Approvals
		settings.Setting{
			Key: "APPROVAL_CHAINS_FROM_DB", Group: "Approvals", Kind: settings.Bool, Default: "false",
			Label:       "Use the approval chains set in IAG Admin",
			Description: "Approvals follow the chains admins edit in IAG Admin (who approves, in what order, above which amounts), each record keeping the chain version it started on. Off: the built-in rules apply. Turn on one service at a time after a rehearsal.",
			Critical:    true,
			Current:     func() any { return c.ApprovalChainsFromDB },
		},

		settings.Setting{
			Key: "REQUESTS_ON_PLATFORM", Group: "Approvals", Kind: settings.Bool, Default: "false",
			Label:       "Approve general, payment, oral-payment and equipment requests here",
			Description: "On: these requests are raised and approved on the platform, on the chains set in IAG Admin (needs \"Use the approval chains set in IAG Admin\" on too). Off: Finance approves them in the ERP, the platform only shows the ERP's decisions, and every raise, edit and approval here is refused. Turn on only once the ERP stops approving them and the clone no longer copies them in.",
			Critical:    true,
			Current:     func() any { return c.RequestsOnPlatform },
		},

		// Approvals
		settings.Setting{
			Key: "CONTRACTS_REQUIRE_PROCUREMENT_APPROVAL", Group: "Approvals", Kind: settings.Bool, Default: "true",
			Label:       "Wait for Procurement's approval before a requisition becomes a contract",
			Description: "On: a requisition can only be converted once Procurement has approved it. Off: conversion skips that check.",
			ConnectsTo:  "procurement",
			Current:     func() any { return RequireProcurementApproval() },
		},
		settings.Setting{
			Key: "PROCUREMENT_OUTCOME_CONSUMER_ENABLED", Group: "Approvals", Kind: settings.Bool, Default: "true",
			Label:       "Record Procurement's decisions",
			Description: "Listen for Procurement's approve and reject decisions on requisitions. Off: requisitions stay awaiting Procurement. Needs the event bus address.",
			ConnectsTo:  "procurement",
			Current: func() any {
				return !strings.EqualFold(strings.TrimSpace(os.Getenv("PROCUREMENT_OUTCOME_CONSUMER_ENABLED")), "false")
			},
		},

		// Reminders and alerts
		settings.Setting{
			Key: "MILESTONE_REMINDER_DAYS", Group: "Reminders", Kind: settings.Int, Default: "7",
			Label:       "Remind about milestones due within (days)",
			Description: "A milestone due within this many days is reminded once. 0 reminds only on the due day.",
			Current:     func() any { return jobs.MilestoneReminderDays() },
		},
		settings.Setting{
			Key: "NOTIFY_CHANNEL", Group: "Reminders", Kind: settings.Text, Default: "email",
			Label:   "Send contract alerts by",
			Current: func() any { return events.NotifyChannel() },
		},
		settings.Setting{
			Key: "NOTIFY_DEFAULT_RECIPIENT", Group: "Reminders", Kind: settings.Text,
			Label:       "Send contract alerts to",
			Description: "The desk that gets alerts nobody else is addressed. Unset: those alerts are not sent.",
			Current:     func() any { return events.DefaultNotifyRecipient() },
		},

		// Events
		settings.Setting{
			Key: "EVENT_BUS_ENABLED", Group: "Events", Kind: settings.Bool, Default: "false",
			Label:       "Publish events",
			Description: "Announce contract changes and reminders on the event bus for other tools to follow. Off: other tools are not told.",
			Current:     func() any { return strings.EqualFold(os.Getenv("EVENT_BUS_ENABLED"), "true") },
		},

		// Documents
		settings.Setting{
			Key: "S3_ENDPOINT", Group: "Documents", Kind: settings.Address,
			Label:       "Document storage address",
			Description: "S3-compatible bucket for contract documents. Unset (or incomplete): document uploads are off.",
			Current:     func() any { return c.S3.Endpoint },
		},
		settings.Setting{
			Key: "S3_BUCKET", Group: "Documents", Kind: settings.Text,
			Label: "Document storage bucket", Current: func() any { return c.S3.Bucket },
		},
		settings.Setting{
			Key: "S3_REGION", Group: "Documents", Kind: settings.Text, Default: "auto",
			Label: "Document storage region", Current: func() any { return c.S3.Region },
		},
		settings.Setting{
			Key: "S3_USE_SSL", Group: "Documents", Kind: settings.Bool, Default: "true",
			Label:       "Use a secure connection to document storage",
			Description: "Only a literal \"false\" turns it off.",
			Current:     func() any { return c.S3.UseSSL },
		},

		// Limits
		settings.Setting{
			Key: "RATE_LIMIT_PER_MINUTE", Group: "Limits", Kind: settings.Int, Default: "120",
			Label:   "Requests allowed per minute for each caller",
			Current: func() any { return c.RateLimitPerMin },
		},
		settings.Setting{
			Key: "MAX_BODY_BYTES", Group: "Limits", Kind: settings.Int, Default: "8388608",
			Label:   "Largest request body (bytes)",
			Current: func() any { return c.MaxBodyBytes },
		},
		settings.Setting{
			Key: "REQUEST_TIMEOUT_SECONDS", Group: "Limits", Kind: settings.Duration, Default: "30s",
			Label:       "Longest time a request may take",
			Description: "Set in seconds. 0 turns the limit off.",
			Current:     func() any { return c.RequestTimeout },
		},

		// Connections
		settings.Setting{Key: "CHAT_API_URL", Group: "Connections", Kind: settings.Address, ConnectsTo: "platform",
			Label: "Chat address", Description: "Unset: contract discussion threads are off.",
			Current: func() any { return c.ChatAPIURL }},
		settings.Setting{Key: "UPSTREAM_ERP", Group: "Connections", Kind: settings.Address, ConnectsTo: "hr",
			Label: "HR address", Description: "Where the contract manager is picked from HR's staff list. Unset: that list is not available here.",
			Current: func() any { return c.UpstreamERP }},
		settings.Setting{Key: "KAFKA_BROKERS", Group: "Connections", Kind: settings.Address,
			Label: "Event bus", Current: func() any { return events.ParseBrokers(os.Getenv("KAFKA_BROKERS")) }},
		settings.Setting{Key: "CORS_ALLOWED_ORIGINS", Group: "Connections", Kind: settings.List,
			Label:       "Web apps allowed to call Contract Management",
			Description: "Older names CORS_ALLOW_ORIGIN, CORS_ORIGIN, ALLOWED_ORIGINS and CORS_ORIGINS are read too. Required in production.",
			Current:     func() any { return c.AllowedOrigins }},
	)
}

// SettingsHandler serves the report, behind the same permission as the other
// admin reads (audit.read).
func (c *AdminController) SettingsHandler(cfg config.Config) http.HandlerFunc {
	h := SettingsRegistry(cfg).Handler()
	return func(w http.ResponseWriter, r *http.Request) {
		if !requirePerm(r.Context(), c.model, w, "audit.read") {
			return
		}
		h(w, r)
	}
}
