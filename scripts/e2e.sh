#!/bin/bash

# Golwarc End-to-End Tests
# Starts Redis, MySQL and RabbitMQ from docker/docker-compose.test.yaml, runs
# tests/e2e against them and removes them again. The containers get free ports and
# their own project name, so services that already run are neither used nor changed.

set -euo pipefail
cd "$(dirname "$0")/.."

export COMPOSE_PROJECT_NAME="golwarc-e2e-$$" # never one from the environment: it is removed at the end

compose() {
    # Docker picks a free port for port 0
    TEST_REDIS_PORT=127.0.0.1:0 \
    TEST_MYSQL_PORT=127.0.0.1:0 \
    TEST_RABBITMQ_PORT=127.0.0.1:0 \
    TEST_RABBITMQ_MANAGEMENT_PORT=127.0.0.1:0 \
        docker compose -f docker/docker-compose.test.yaml "$@"
}

trap 'compose down --volumes' EXIT
compose up --detach redis-test mysql-test rabbitmq-test

# "compose port" prints 127.0.0.1:<port>
redis_addr=$(compose port redis-test 6379)
mysql_addr=$(compose port mysql-test 3306)
rabbitmq_addr=$(compose port rabbitmq-test 5672)

# The tests default to the credentials in the compose file
unset TEST_REDIS_PASSWORD TEST_MYSQL_USER TEST_MYSQL_PASSWORD TEST_MYSQL_DATABASE

TEST_REDIS_ADDR="$redis_addr" \
TEST_MYSQL_HOST="${mysql_addr%:*}" \
TEST_MYSQL_PORT="${mysql_addr##*:}" \
TEST_RABBITMQ_URL="amqp://guest:guest@$rabbitmq_addr/" \
    go test -count=1 -v ./tests/e2e/
