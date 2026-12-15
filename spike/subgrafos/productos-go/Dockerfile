ARG SV_IMG_GO
ARG SV_IMG_DISTROLESS
FROM ${SV_IMG_GO} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go vet ./... && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /productos .

FROM ${SV_IMG_DISTROLESS}
COPY --from=build /productos /productos
EXPOSE 8080
ENTRYPOINT ["/productos"]
