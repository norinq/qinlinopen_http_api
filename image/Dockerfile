FROM --platform=$BUILDPLATFORM golang:1.27.5 AS build
WORKDIR /build
COPY go.mod ./
COPY src/*.go src/
COPY src/web/ src/web/
RUN go vet ./src
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="${TARGETVARIANT#v}" go build -trimpath -ldflags="-s -w" -o /qinlin ./src

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /qinlin /qinlin
COPY --from=build /build/src/web/ /web/
WORKDIR /app
ENV QINLIN_ADDR=:8080 QINLIN_WEB_DIR=/web
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/qinlin"]
