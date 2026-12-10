# syntax=docker/dockerfile:1

# ---- build ----
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/seed ./cmd/seed

# ---- run ----
# distroless/static: no shell, includes CA certificates (Neon TLS, eSewa, FCM, Resend).
FROM gcr.io/distroless/static-debian12
WORKDIR /app
COPY --from=build /out/api /out/seed /app/
COPY migrations /app/migrations
# APP_ENV and all secrets come from Railway variables.
ENV STORAGE_DIR=/app/storage
EXPOSE 8080
ENTRYPOINT ["/app/api"]
