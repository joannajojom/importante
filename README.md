# Google Drive → Bamboo Trigger

A small Go program that polls a Google Drive folder for new files and queues a
Bamboo build whenever new files are detected.

## How it works

1. On each run the program reads `state.json` to find the timestamp of the
   previous check.
2. It queries the Google Drive API for files inside the configured folder that
   were **created after** that timestamp.
3. If at least one new file is found it calls the Bamboo queue REST endpoint
   for the configured plan key.
4. It writes the current timestamp back to `state.json` so the next run only
   picks up files created after this run.

Run it on a schedule (cron, Kubernetes CronJob, etc.) to get continuous polling.

## Prerequisites

* A **Google Cloud service account** with *Google Drive API* enabled.
  Download the JSON key file and grant the service account viewer access to the
  target Drive folder.
* A **Bamboo personal-access token** (or a `user:password` Basic-auth string).

## Environment variables

| Variable | Required | Default | Description |
|---|---|---|---|
| `GDRIVE_CREDENTIALS_FILE` | no | `credentials.json` | Path to the service-account JSON key |
| `GDRIVE_FOLDER_ID` | **yes** | — | Google Drive folder ID to watch |
| `STATE_FILE` | no | `state.json` | Path where the last-checked timestamp is stored |
| `BAMBOO_BASE_URL` | **yes** | — | Bamboo base URL, e.g. `https://bamboo.example.com` |
| `BAMBOO_PLAN_KEY` | **yes** | — | Bamboo plan key, e.g. `PROJ-PLAN` |
| `BAMBOO_TOKEN` | **yes** | — | Bearer token for the Bamboo REST API |

## Build & run

```bash
go mod tidy
go build -o gdrive-bamboo-trigger .

export GDRIVE_FOLDER_ID="1AbCdEfGhIjKlMnOpQrStUvWx"
export BAMBOO_BASE_URL="https://bamboo.example.com"
export BAMBOO_PLAN_KEY="MYPROJ-BUILD"
export BAMBOO_TOKEN="your-bamboo-pat"

./gdrive-bamboo-trigger
```

## Cron example

```cron
*/5 * * * * /opt/gdrive-bamboo-trigger/gdrive-bamboo-trigger >> /var/log/gdrive-bamboo.log 2>&1
```

## Docker

```dockerfile
FROM golang:1.21-alpine AS builder
WORKDIR /app
COPY . .
RUN go mod tidy && go build -o gdrive-bamboo-trigger .

FROM alpine:3.19
WORKDIR /app
COPY --from=builder /app/gdrive-bamboo-trigger .
CMD ["./gdrive-bamboo-trigger"]
```
