# Router del spike: Cosmo Router (commit de router@0.386.0) con el módulo svtenant.
ARG SV_IMG_GO
ARG SV_IMG_DISTROLESS
FROM ${SV_IMG_GO} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go vet ./... && go test ./svtenant/ && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /router .

FROM ${SV_IMG_DISTROLESS}
COPY --from=build /router /router
ENTRYPOINT ["/router"]
