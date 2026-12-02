# syntax=docker/dockerfile:1
FROM golang:1.26.11-bookworm AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN go build -mod=readonly -trimpath -o /out/duty-bot ./cmd/duty-bot \
    && mkdir -p /out/data && touch /out/data/.keep

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/duty-bot /app/duty-bot
COPY --from=build --chown=65532:65532 /out/data/ /data/
USER 65532:65532
WORKDIR /app
ENV DB_PATH=/data/duty.db
ENTRYPOINT ["/app/duty-bot"]
CMD ["run"]
