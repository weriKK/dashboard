#!/usr/bin/env bash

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
if [ -z "$1" ]; then
  echo "Error: Missing build number"
  echo "Usage: ./deploy.sh <build_number>"
  echo "Example: ./deploy.sh 1"
  exit 1
fi

# Admin password is loaded from a dedicated env file on the host (not from
# shell rc files or CI). Keep it out of the repository and out of the shell.
ENV_FILE="$HOME/dashboard.env"
if [ ! -f "$ENV_FILE" ]; then
  echo "Error: $ENV_FILE not found. Create it on the host:"
  echo "  install -m 600 /dev/null $ENV_FILE"
  echo "  echo 'DASHBOARD_ADMIN_PASSWORD=<value>' >> $ENV_FILE"
  exit 1
fi

# Warn (don't fail) if the file is readable by group/other
if [ "$(stat -c %a "$ENV_FILE" 2>/dev/null)" != "600" ]; then
  echo "Warning: $ENV_FILE permissions are not 600; run: chmod 600 $ENV_FILE"
fi

# Fail fast if the password is missing/empty: without it (and without enrolled
# passkeys) the backend starts fail-closed and NOBODY can log in.
if ! grep -qE '^DASHBOARD_ADMIN_PASSWORD=.+' "$ENV_FILE"; then
  echo "Error: $ENV_FILE exists but has no non-empty DASHBOARD_ADMIN_PASSWORD="
  echo "       Adding a line like: DASHBOARD_ADMIN_PASSWORD='value'"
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

# Validate input
if ! validate_build_number "$BUILD_NUMBER"; then
    exit 1
fi

DASHBOARD_VERSION="v${BUILD_NUMBER}"

echo "Deploying $IMAGE_NAME with build: $BUILD_NUMBER"
echo "Dashboard version: $DASHBOARD_VERSION"

# Pull new image
echo "Pulling new image..."
if ! docker pull $IMAGE_NAME:$BUILD_NUMBER; then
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
docker compose -f - up -d <<EOF
services:
  $CONTAINER_NAME:
    image: $IMAGE_NAME:$BUILD_NUMBER
    container_name: $CONTAINER_NAME
    restart: unless-stopped
    ports:
      - "8080:8080"
    environment:
      - DASHBOARD_VERSION=${DASHBOARD_VERSION}
    env_file:
      - "${ENV_FILE}"
    volumes:
      - "$(pwd)/config.yaml:/home/config.yaml:ro"
      - "$(pwd)/data:/home/data"
    networks:
      - mynet

networks:
  mynet:
    driver: bridge
EOF

if [ $? -ne 0 ]; then
  echo "Error: Docker Compose failed"
  exit 1
fi

# Verify the container is running
if ! docker ps | grep -q "$CONTAINER_NAME"; then
    echo "Error: Container failed to start"
    echo "Checking container logs:"
    docker logs "$CONTAINER_NAME"
    exit 1
fi

echo "Deployment complete!" 

