# IAG Contract Management — platform integration

Go/Gin service behind the **API gateway**, using **iag-authentication** for
identity (JWKS + `aud=iag.contract-management`) and **Postgres** (`iag_contracts`
schema) for contract workspace data.

## Services

| Service | Integration |
|---------|-------------|
| **iag-authentication** | RS256 JWT verification; permission catalogue registered at boot |
| **iag-api-gateway** | Public ingress at `/api/v1/contract-management/v1/...` |
| **iag-notifications** | Consumes `contracts.alert.raised` on `iag.commercial` |
| **Postgres** | Schema `iag_contracts`, role `svc_iag_contracts` |
| **Kafka (Redpanda)** | Publishes domain events to `iag.commercial` when `EVENT_BUS_ENABLED=true` |

## Environment

| Variable | Purpose |
|----------|---------|
| `PORT` | Listen port (default `4103`; Railway health checks use this) |
| `DATABASE_URL` | Postgres (`svc_iag_contracts` on `iag_platform`) |
| `JWT_ISSUER` / `JWKS_URL` | Platform token verification |
| `AUDIENCE` | `iag.contract-management` |
| `SERVICE_CLIENT_ID` / `SERVICE_CLIENT_SECRET` | Outbound calls (permissions register) |
| `ALLOWED_ORIGINS` | CORS (required in production) |
| `TRUSTED_PROXIES` | Gateway/load-balancer CIDRs for correct client IP |
| `EVENT_BUS_ENABLED` | `true` to publish to Kafka |
| `KAFKA_BROKERS` | Comma-separated broker list |
| `NOTIFY_DEFAULT_RECIPIENT` | Email for assistance/milestone alerts |
| `MILESTONE_REMINDER_DAYS` | Jobs CLI: due-soon window (default `7`) |
| `PROCUREMENT_OUTCOME_CONSUMER_ENABLED` | `false` stops the procurement outcome consumer (runs whenever `KAFKA_BROKERS` is set) |
| `CONTRACTS_REQUIRE_PROCUREMENT_APPROVAL` | `false` lets a requisition convert to a contract before procurement decides (default: held) |

See `config/.env.production.example` for a full production template.

## Events (Kafka)

Topic: **`iag.commercial`** (source `iag.contract-management`)

| Type | When |
|------|------|
| `contracts.contract.created` | Contract created |
| `contracts.contract.updated` | Contract patched while linked to a PM project, or when it leaves one (`pmProjectId` "" = unlinked; `previousPmProjectId` = the project it left) |
| `contracts.contract.status_changed` | Status field changed |
| `contracts.contract.deleted` | Contract deleted |
| `contracts.assistance.requested` | Assistance message posted |
| `contracts.milestone.due_soon` | Jobs CLI finds milestone within reminder window |
| `contracts.alert.raised` | Notification dispatch envelope (→ iag-notifications) |
| `contracts.requisition.approved` | Governance requisition approved here → procurement imports it as **Pending Approval** and re-approves it against the department budget |
| `contracts.requisition.converted` | Requisition converted into a contract → procurement marks its copy of the request converted |
| `contracts.payment.authorized` | Payment authorized → finance books the payable |
| `contracts.payment.paid` | Payment paid → finance settles that payable; PM records the spend on the project |
| `contracts.variation.approved` | Variation approved → PM updates the contract's value on the project |

Fields that tie these to the other services:

| Event | Link fields |
|-------|-------------|
| `contracts.requisition.approved` | `requisitionId`, `no`, `department`, `pmProjectId` |
| `contracts.requisition.converted` | `requisitionId`, `no`, `contractId`, `contractNumber`, `contractor`, `partyId`, `value`, `currency`, `pmProjectId` |
| `contracts.payment.authorized` / `.paid` | `paymentId`, `contractId`, `contractNumber`, `contractor`, `partyId`, `currency`, `department`, `pmProjectId` |
| `contracts.variation.approved` | `variationId`, `contractId`, `contractNumber`, `amount`, `contractValue` (after the variation), `currency`, `pmProjectId` |

Governance contracts tied to a project also publish `contracts.contract.created` / `.updated` / `.status_changed` / `.deleted` with `no`, `name`, `status`, `pmProjectId`, `contractId`, `value` and `currency`, which PM uses to link the contract to the project.

`partyId` is the contractor's supplier party (`gov_contractors.party_id`, set with `partyId` on contractor create/PATCH; a UUID or empty), empty when the contractor is not linked to a supplier. Finance files the payable under that supplier.

`pmProjectId` is empty when the contract or requisition has no Project Management project.

### Consumed (group `iag.contract-management.commercial`, dedupe `contracts.processed_events`)

| Type | Effect |
|------|--------|
| `procurement.governance_requisition.approved` | `procurementStatus` → `Procurement approved`; requester notified; the requisition can now be converted |
| `procurement.governance_requisition.rejected` | `procurementStatus` → `Procurement rejected` (+ `procurementNote`); requester notified; conversion refused (409) |
| `party.vendor.upserted` | Mirrors the platform supplier master into `gov_supplier_parties` (migration 027), the source of `GET /api/v1/governance/supplier-parties?q=` for linking a contractor to a supplier |

Payload: `requisitionRef` (requisition no, or id), `procurementRequisitionId`,
`procurementDocNo`, `approvedBy`/`approvedAt` or `rejectedBy`/`rejectedAt`, `reason`.
Between the hand-off and the decision a requisition reads
`procurementStatus: "Awaiting procurement approval"` and `POST /requisitions/:id/convert`
answers 409. Requisitions approved before this hand-off carry no procurement status and
convert as before.

## Jobs

Run milestone reminders (cron / Railway scheduled job):

```bash
/app/jobs --milestone-reminders
```

Compose one-shot worker: `contract-management-jobs` (same image, different command).
`restart: "no"` — it runs once per `docker compose up`; use Railway cron or
`scripts/run-contract-management-jobs.ps1` in the meta-repo for recurring local runs.

## Realtime (intentional split)

| Concern | Where it lives |
|---------|----------------|
| Workspace data freshness | Frontend polls `GET /v1/bootstrap` (or granular REST after mutations) |
| In-app notification inbox | **iag-notifications** WebSocket/SSE (`aud` must include `iag.notifications`) |
| Milestone due-soon email/in-app | Jobs CLI → Kafka `contracts.milestone.due_soon` → notifications pipeline |

This service does **not** ship a workspace WebSocket or Kafka consumer (see
project-management for that pattern). Adding either would require Redis fan-out
and/or consumer wiring — out of scope for the current contract-management v1 API.

## API

| Method | Path | Description |
|--------|------|-------------|
| GET | `/ready` | Readiness (Postgres ping) — gateway/Railway probe |
| GET | `/v1/health/ready` | Same readiness under canonical API prefix |
| GET | `/v1/contracts` | List contracts (`contracts.read`) |
| POST | `/v1/contracts` | Create contract (`contracts.create`) |
| GET | `/v1/bootstrap` | Session bootstrap (authenticated) |
| GET | `/v1/exports/contracts.csv` | CSV export (`reports.read` + `contracts.read`) |

Login and token refresh live on authentication:
`POST /api/v1/authentication/oauth/token`.

## Governance approval desk matrix

The three governance workflows walk chains on the shared `approvalchain`
engine. Since migration 026 the chains are database data —
`contracts.gov_approval_chains` (chain flags) and `contracts.gov_approval_desks`
(one row per stage) — loaded at boot and on reload. Each stage requires its own
permission: the module permission (`payments.update`, `variations.update`,
`requisitions.update`) is still checked first, but no longer signs a stage on
its own.

| Chain | Stages (desk key = stored `step`) | Terminal |
|-------|-----------------------------------|----------|
| `gov.payment` | PM Approval → Finance Review → Payment Authorization → Paid | Paid |
| `gov.variation` | Project Manager → Department Head → Procurement → Management | Approved |
| `gov.requisition` | Project Manager → Department Head → Finance → Management | Approved |

Seeded per desk: `role_patterns '{.+}'` (any group — the permission is the role
check), `allow_requester TRUE`, `min_value 0`; per chain
`no_successive_approver TRUE`. The first stage of a variation/requisition is
recorded against the raiser at creation, so its permission is only needed if
an admin re-cuts the chain.

**Permissions — grant these in auth before deploying**, or only admins can
sign stages (they register automatically at boot, ungranted):

| Permission | Signs |
|------------|-------|
| `contracts.approve_payment_pm_approval` | Payment — PM Approval |
| `contracts.approve_payment_finance_review` | Payment — Finance Review |
| `contracts.approve_payment_payment_authorization` | Payment — Payment Authorization (emits `contracts.payment.authorized`) |
| `contracts.approve_payment_paid` | Payment — Paid |
| `contracts.approve_variation_project_manager` | Variation — Project Manager |
| `contracts.approve_variation_department_head` | Variation — Department Head |
| `contracts.approve_variation_procurement` | Variation — Procurement |
| `contracts.approve_variation_management` | Variation — Management |
| `contracts.approve_requisition_project_manager` | Requisition — Project Manager |
| `contracts.approve_requisition_department_head` | Requisition — Department Head |
| `contracts.approve_requisition_finance` | Requisition — Finance |
| `contracts.approve_requisition_management` | Requisition — Management |
| `contracts.manage_approval_chains` | The admin API below |

Naming rule: `contracts.approve_<chain>_<stage in snake_case>`.

Rules enforced on `POST …/advance` and `…/reject`:

- **Signer = the verified session.** Identity is the token email, else its
  subject; `by` records the display name and `byId` the identity. A `by` field
  in the request body is ignored (logged when it names someone else). A
  session with neither email nor subject gets 403.
- **Per stage:** the caller's groups (plus coarse role) must match one of the
  desk's role patterns and the caller must hold its `requiredPerm`. Reject
  needs the same as advance. Refusal → 403 naming the stage and permission.
- **Segregation of duties:** whoever signed the previous stage cannot sign
  this one (`no_successive_approver`). Steps with `byId` compare on identity;
  older steps (display name only) are compared against the caller's email,
  display name and user id. A desk with `allow_requester FALSE` refuses the
  raiser of a variation/requisition.
- **Admins** (`admin`/`super_admin`) bypass role patterns and stage
  permissions, never segregation of duties.
- Only a pending document can be rejected (else 422).

Admin API (all `contracts.manage_approval_chains`; admins bypass):

| Method | Path | |
|--------|------|-|
| GET | `/v1/governance/approval-chains` | `items` = stored matrix, `live` = what this instance enforces |
| GET | `/v1/governance/approval-chains/:chain` | One stored chain |
| PUT | `/v1/governance/approval-chains/:chain` | Replace the chain: `{label?, noSuccessiveApprover?, terminalLabel?, desks:[{desk, label?, rolePatterns?, requiredPerm, minValue?, allowRequester}]}` |
| POST | `/v1/governance/approval-chains/reload` | Re-read the stored matrix into this instance |

**`APPROVAL_CHAINS_FROM_DB=true`** (default off) moves these chains onto the platform chain store (`approval_chains`, service `contract-management`). The first start seeds each chain as version 1 from the matrix above, so nothing changes until someone edits a chain. Then, at the same URLs and again under `/v1/approval-chains` and `/v1/admin/approval-chains`:

| Method | Path | Notes |
|---|---|---|
| GET | `…/approval-chains`, `…/approval-chains/:chain[?version=N]` | Signed-in users: `{service, items}` of active versions |
| GET | `…/admin/approval-chains`, `…/admin/approval-chains/:chain/history` | `contracts.manage_approval_chains` |
| PUT | `…/admin/approval-chains/:chain` | Saves a draft (version N+1). Refused if it drops the Payment Authorization desk, has a value band, a skippable desk, an unknown permission, too few desks or another terminal label |
| POST | `…/admin/approval-chains/:chain/confirm` | All three chains move money: a different person holding `finance.confirm_money_approval_chains` must confirm |
| DELETE | `…/admin/approval-chains/:chain/draft`, POST `…/admin/approval-chains/reload` | Discard / re-read |

`PUT`-replaces and `POST …/approval-chains/reload` of the stored-matrix API are not mounted while the switch is on. Payments, variations and requisitions carry `chainKey` (`gov.payment@2`): the version they were raised on, which they keep walking after the chain changes. Records already in flight at the first start are pinned to version 1 when their stage list matches it.

PUT validates by compiling the chain into an engine registry before writing
(400 on: unknown chain, blank/duplicate desk, empty or uncatalogued
`requiredPerm`, bad regex, `minValue ≠ 0`, changed terminal label, too few
desks, a payment chain without `Payment Authorization`). Changing the desk
*sequence* (add/remove/rename/reorder) is refused with 409 while any document
of the chain is in flight (payments not `Paid`, variations `Pending`,
requisitions `Pending Approval`); labels, role patterns, permissions and flags
can change any time and apply from the next action. The edit is live on the
instance that served it at once; other replicas need `POST …/reload` (or a
restart).

If the stored matrix cannot be read or is invalid at boot, the service logs an
error and enforces the built-in matrix, which is identical to the seed and
equally strict — never an any-role fallback.

## Local development

```bash
# Full platform stack
docker compose -f deploy/docker-compose.yml up -d contract-management

# Via gateway
curl http://localhost:8080/api/v1/contract-management/ready

# Smoke test
./scripts/smoke_test.sh
```

## Document storage (S3-compatible)

Governance contract documents are uploaded to an S3-compatible bucket (AWS S3 /
Cloudflare R2 / MinIO) using **presigned URLs** — the service signs URLs
(stdlib SigV4, path-style) and the browser PUTs/GETs the object directly; file
bytes never pass through the service.

Configure via env (`S3_ENDPOINT`, `S3_REGION`, `S3_BUCKET`, `S3_ACCESS_KEY_ID`,
`S3_SECRET_ACCESS_KEY`, `S3_USE_SSL`). When unset the upload endpoints return
`503` and the rest of the service is unaffected.

**Bucket CORS is required** — the browser uploads/downloads cross-origin, so the
bucket must allow `PUT` and `GET` (and `OPTIONS` preflight) from the app origin,
e.g.:

```json
[{ "AllowedOrigins": ["https://<app-origin>"],
   "AllowedMethods": ["GET", "PUT"],
   "AllowedHeaders": ["*"],
   "ExposeHeaders": ["ETag"] }]
```

Endpoints (under `/v1/governance`): `POST /contracts/:id/documents/presign`,
`POST /contracts/:id/documents`, `DELETE /contracts/:id/documents/:docId`,
`GET /documents/url?key=`, and the portal download `GET
/portal/contracts/:id/documents/:docId/url`.

## Railway

See [RAILWAY.md](./RAILWAY.md).
