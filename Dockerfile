FROM golang:1-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/viewthen ./cmd/viewthen

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
	&& addgroup -S viewthen \
	&& adduser -S -G viewthen viewthen

COPY --from=builder /out/viewthen /usr/local/bin/viewthen

USER viewthen

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/viewthen"]
CMD ["serve"]
