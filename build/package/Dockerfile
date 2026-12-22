FROM golang:1.27.5-alpine AS builder

WORKDIR /app
# Dependencies first, so a code change does not download them again.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/stash .


FROM gcr.io/distroless/static-debian13:nonroot

COPY --from=builder /out/stash /stash

ENTRYPOINT ["/stash"]
