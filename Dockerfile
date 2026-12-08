# syntax=docker/dockerfile:1

FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml* ./
RUN corepack enable && pnpm install --frozen-lockfile || pnpm install
COPY web/ ./
RUN pnpm build

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The frontend build output is not committed; embed the freshly built one.
COPY --from=web /src/internal/ui/dist ./internal/ui/dist
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/egw ./cmd/egw

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 egw
WORKDIR /app
COPY --from=build /out/egw /app/egw
RUN mkdir -p /app/providers /app/billing.wal /app/data && chown -R egw:egw /app
USER egw
ENV EG_LISTEN=0.0.0.0:4327 EG_PROVIDERS_DIR=/app/providers EG_DB_DRIVER=sqlite EG_DB_DSN=/app/data/gateway.db
EXPOSE 4327
ENTRYPOINT ["/app/egw"]
