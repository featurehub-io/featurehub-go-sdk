# Use the official Golang image as the parent image
FROM golang:alpine AS builder

RUN apk add --no-cache ca-certificates git
# Set the working directory to /go/src/app
WORKDIR /go/src/app

# Copy the current directory contents into the container at /go/src/app
COPY . /go/src/app

# Install any needed packages
RUN go mod download

# Build the static binary
# CGO_ENABLED=0 ensures a statically linked binary, making it portable to the final scratch image
RUN CGO_ENABLED=0 GOOS=linux go build -a -installsuffix cgo -o bin/todo-server ./examples/todo-server

# The todo-server end-to-end tests (docker build --target e2e-tests), which run against a running todo server
FROM builder AS e2e-builder
RUN CGO_ENABLED=0 GOOS=linux go test -c -tags e2e -o bin/todo-server-tests ./examples/todo-server-tests

FROM scratch AS e2e-tests
COPY --from=e2e-builder /go/src/app/bin/todo-server-tests ./
USER 65534:65534
ENTRYPOINT ["/todo-server-tests", "-test.v"]

FROM scratch

COPY --from=builder /go/src/app/bin/todo-server ./
# Run as an unprivileged user (scratch has no /etc/passwd, so use the numeric nobody uid/gid)
USER 65534:65534
# Expose port 8099 for the application
EXPOSE 8099

# Run the http-service
ENTRYPOINT ["/todo-server"]
