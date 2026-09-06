# Stage 1: Build the binary
FROM golang:1.25-alpine AS builder

WORKDIR /app

# Install dependencies required for building some Go packages
RUN apk add --no-cache git

# Pre-copy/cache go.mod for pre-downloading dependencies
COPY go.mod go.sum ./
RUN GO111MODULE=on go mod download

# Copy the source code
COPY . .

# Build the binary
# CGO_ENABLED=0 ensures a static binary, crucial for running in a minimal Alpine image
RUN CGO_ENABLED=0 GOOS=linux GO111MODULE=on go build -a -installsuffix cgo -o file-upload-server ./cmd/server/main.go

# Stage 2: Minimal runtime image
FROM alpine:3.19

WORKDIR /app

# Install CA certificates for making HTTPS calls (e.g. to Gemini API or AWS S3)
RUN apk --no-cache add ca-certificates tzdata

# Copy the binary from the builder stage
COPY --from=builder /app/file-upload-server .

# Expose the port the server listens on
EXPOSE 8080

# Command to run the executable
ENTRYPOINT ["./file-upload-server"]
