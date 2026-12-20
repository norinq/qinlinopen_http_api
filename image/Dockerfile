FROM --platform=$BUILDPLATFORM golang:1.27.5 AS build
WORKDIR /build
COPY go.mod ./
COPY src/*.go src/
RUN go vet ./src
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
RUN install -d -o 1000 -g 1000 -m 0755 /runtime/config \
    && mkdir -p /runtime/tmp && chmod 1777 /runtime/tmp \
    && CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="${TARGETVARIANT#v}" \
       go build -trimpath -ldflags="-s -w -X main.defaultHTTPPort=80" -o /runtime/qinlin ./src

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /runtime/ /
COPY src/web/ /web/
WORKDIR /app
ENV HTTP_PORT=80
EXPOSE 80
USER 1000:1000
ENTRYPOINT ["/qinlin", "-config", "/config"]
