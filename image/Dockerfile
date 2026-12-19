FROM --platform=$BUILDPLATFORM golang:1.27.5 AS build
WORKDIR /build
COPY go.mod ./
COPY src/*.go src/
RUN go vet ./src
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="${TARGETVARIANT#v}" go build -trimpath -ldflags="-s -w" -o /qinlin ./src

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /qinlin /qinlin
COPY src/web/ /web/
WORKDIR /app
ENV HTTP_PORT=8080
EXPOSE 8080
USER 1000:1000
ENTRYPOINT ["/qinlin"]
