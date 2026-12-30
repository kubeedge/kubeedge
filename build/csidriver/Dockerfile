FROM golang:1.25.14-alpine3.23 AS builder

ARG GO_LDFLAGS

COPY . /go/src/github.com/kubeedge/kubeedge
WORKDIR /go/src/github.com/kubeedge/kubeedge

RUN CGO_ENABLED=0 go build -v -o /usr/local/bin/csidriver -ldflags="${GO_LDFLAGS} -w -s" \
./cloud/cmd/csidriver

FROM alpine:3.21

COPY --from=builder /usr/local/bin/csidriver /usr/local/bin/csidriver

ENTRYPOINT ["csidriver"]
