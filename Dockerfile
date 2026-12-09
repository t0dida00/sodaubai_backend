# Production image of the API and its command-line tools (migrate, editor).
# The crawler is not part of it: it needs Chrome and a person who can see the
# login window, so it runs on a desktop machine (see deploy/README.md).
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/api ./cmd/migrate ./cmd/editor

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app \
    && mkdir -p /data/media && chown app /data/media
COPY --from=build /out/ /app/
USER app
WORKDIR /app
ENV HOST=0.0.0.0 PORT=8080 MEDIA_DIR=/data/media
EXPOSE 8080
CMD ["/app/api"]
