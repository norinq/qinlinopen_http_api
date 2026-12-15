FROM --platform=$BUILDPLATFORM golang:1.27.5 AS build
WORKDIR /src
COPY go.mod main.go ./
COPY internal/ internal/
COPY tests/integration/ tests/integration/
RUN go test ./... && go vet ./...
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="${TARGETVARIANT#v}" go build -trimpath -ldflags="-s -w" -o /qinlin .

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /qinlin /qinlin
WORKDIR /app
ENV QINLIN_ADDR=:8080
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/qinlin"]
