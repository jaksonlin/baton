FROM golang:1.26 AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/baton ./cmd/baton

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/baton /baton
VOLUME ["/data"]
EXPOSE 8080

ENV BATON_LISTEN=:8080 \
    BATON_DB=/data/baton.db \
    BATON_KEY=/data/server.key

ENTRYPOINT ["/baton", "serve"]
