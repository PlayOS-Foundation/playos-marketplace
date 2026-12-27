# PlayOS marketplace publishing service (Sprint 117)
FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/marketplaced ./cmd/marketplaced

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=build /out/marketplaced /usr/local/bin/marketplaced
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/marketplaced"]
