#!/usr/bin/env bash
set -euo pipefail

# Function to validate build number (positive integer)
validate_build_number() {
    if ! [[ $1 =~ ^[1-9][0-9]*$ ]]; then
        echo "Error: Build number must be a positive integer"
        echo "Example: 1, 2, 3, etc."
        return 1
    fi
    return 0
}

# Check if build number is provided
if [ -z "${1:-}" ]; then
  echo "Error: Missing build number"
  echo "Usage: ./deploy.sh <build_number>"
  echo "Example: ./deploy.sh 1"
  exit 1
fi

if [ ! -f "config.yaml" ]; then
  echo "Error: config.yaml not found in $(pwd)"
  echo "Place your configuration at ./config.yaml on the host before deploying"
  exit 1
fi

BUILD_NUMBER=$1
IMAGE_NAME="kovadocker/dashboard-backend"
CONTAINER_NAME="dashboard-backend"
HEALTH_URL="http://127.0.0.1:8080/api/healthz"

# Validate input
if ! validate_build_number "$BUILD_NUMBER"; then
    exit 1
fi

DASHBOARD_VERSION="v${BUILD_NUMBER}"

echo "Deploying $IMAGE_NAME with build: $BUILD_NUMBER"
echo "Dashboard version: $DASHBOARD_VERSION"

# Pull new image
echo "Pulling new image..."
if ! docker pull "$IMAGE_NAME:$BUILD_NUMBER"; then
    echo "Error: Failed to pull new image"
    exit 1
fi

# Ensure host data directory exists for database volume
DATA_DIR="$(pwd)/data"
if [ ! -d "$DATA_DIR" ]; then
  echo "Creating data directory at $DATA_DIR"
  mkdir -p "$DATA_DIR"
fi

# Create or replace the container using docker compose
if ! docker compose -f - up -d <<EOF
services:
  $CONTAINER_NAME:
    image: $IMAGE_NAME:$BUILD_NUMBER
    container_name: $CONTAINER_NAME
    restart: unless-stopped
    ports:
      # Bind to loopback only — the reverse proxy on this host forwards to it.
      # Change to "8080:8080" only if direct external access is intended.
      - "127.0.0.1:8080:8080"
    environment:
      - DASHBOARD_VERSION=${DASHBOARD_VERSION}
    volumes:
      - "$(pwd)/config.yaml:/home/config.yaml"
      - "$(pwd)/data:/home/data"
    networks:
      - mynet

networks:
  mynet:
    driver: bridge
EOF
then
  echo "Error: Docker Compose failed"
  exit 1
fi

# Verify the container is running (exact name match — a substring grep would
# accept any container whose name contains this one)
if ! docker ps --format '{{.Names}}' | grep -qx "$CONTAINER_NAME"; then
    echo "Error: Container failed to start"
    echo "Checking container logs:"
    docker logs "$CONTAINER_NAME"
    exit 1
fi

# Post-deploy smoke test: the health endpoint must answer before the deploy
# counts as good. curl retries connection-refused/5xx while the app starts.
echo "Smoke testing $HEALTH_URL ..."
if ! curl -fsS --retry 5 --retry-delay 2 --retry-connrefused "$HEALTH_URL"; then
    echo "Error: smoke test failed — $HEALTH_URL did not answer"
    echo "Checking container logs:"
    docker logs "$CONTAINER_NAME"
    exit 1
fi

echo "Deployment complete!"

