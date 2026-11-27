FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/sono-bot ./cmd/sono-bot

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata && adduser -D -H sono-bot && mkdir /data && chown sono-bot /data
USER sono-bot
WORKDIR /data
ENV DATABASE_PATH=/data/sono-bot.db
COPY --from=build /out/sono-bot /usr/local/bin/sono-bot
ENTRYPOINT ["sono-bot"]
