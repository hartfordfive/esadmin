FROM golang:1.24 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Passed by `make docker`; .git is usually not in the build context.
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
RUN CGO_ENABLED=0 go build -buildvcs=false \
    -ldflags "-s -w -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}" -o /esadmin .

FROM gcr.io/distroless/static:nonroot
COPY --from=build /esadmin /esadmin
EXPOSE 8080
ENTRYPOINT ["/esadmin"]
CMD ["run", "-c", "/etc/esadmin/config.yaml"]
