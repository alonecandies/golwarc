# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Mock implementations for unit testing (`mocks/mocks.go`)
- `Health()` method to DI container for service health checks
- GitHub Actions CI workflow with lint, test, and coverage
- URL validation tests with SSRF protection coverage
- Rate limiting for Playwright crawler

### Changed

- Updated Playwright client to use locator-based APIs (replaced deprecated page-level methods)
- Fixed spider.go to avoid embedded field access pattern
- The `tls` sections of the config file take effect. `config.example.yaml` used to have `enabled: true` with placeholder paths there; a `config.yaml` copied from it needs `enabled: false` or real paths, for Redis and for MySQL
- The `Page`, `Product` and `Article` models need MySQL 8.0.13 or later: their unique index is on a hash of the URL
- Ferret sends a failed request only once; `FerretConfig.MaxRetries` asks for more attempts
- `SoupClient.Post` sends its data in the request body, not in the URL, and returns the response
- Go 1.26 or later is required
- The Playwright library moved to `github.com/mxschmitt/playwright-go`. Code that uses its types, such as the `playwright.Page` from `GetPage`, has to import it from there
- `PuppeteerClient.EvaluateWithArgs` no longer ignores its arguments. A script that gets any has to be a function, such as `(a, b) => a + b`

### Added

- CONTRIBUTING.md with contribution guidelines
- CHANGELOG.md for version history tracking
- URL validation for crawler security

## [1.0.0] - 2025-12-27

### Added

- Initial release
- Dependency injection container with conditional initialization
- Cache implementations: LRU, Redis
- Database clients: MySQL, PostgreSQL, ClickHouse, BigTable
- Message queue clients: Kafka, RabbitMQ
- Crawler implementations: Colly, Playwright, Selenium, Puppeteer, Spider, Soup, Ferret
- Configuration management with Viper
- Structured logging with Zap
- Temporal workflow integration
- Comprehensive test suite
- Docker Compose setup for development
