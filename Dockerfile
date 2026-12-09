FROM golang:1.27.4-alpine AS builder

WORKDIR /app

# Copy go.mod and go.sum files
COPY go.mod go.sum ./
RUN go mod download

# Copy the source code
COPY . .

# Build a static binary
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o unshortened .

# Final stage
FROM alpine:3.24

WORKDIR /app

# Copy the binary from the builder stage
COPY --from=builder /app/unshortened .

# Create a non-root user with a fixed numeric ID, so Kubernetes'
# runAsNonRoot can verify it, and switch to it
RUN adduser -D -u 10001 appuser
USER 10001

# Expose the port the app runs on
ENV PORT=8080
EXPOSE 8080

# The binary checks its own /healthz, so no curl or wget is needed
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["./unshortened", "-healthcheck"]

# Command to run the executable
ENTRYPOINT ["./unshortened"]
