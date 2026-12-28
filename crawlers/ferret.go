package crawlers

import (
	"context"
	"fmt"
	"time"

	"github.com/MontFerret/ferret/pkg/compiler"
	"github.com/MontFerret/ferret/pkg/drivers"
	"github.com/MontFerret/ferret/pkg/drivers/cdp"
	"github.com/MontFerret/ferret/pkg/drivers/http"
	"github.com/MontFerret/ferret/pkg/runtime"
)

// FerretClient wraps Ferret FQL (Ferret Query Language) operations
type FerretClient struct {
	compiler *compiler.Compiler
	ctx      context.Context
	cdp      *cdp.Driver // nil unless FerretConfig.UseCDP is set
}

// FerretConfig holds Ferret configuration
type FerretConfig struct {
	UseCDP     bool          // Use Chrome DevTools Protocol driver (needs a Chrome listening on 127.0.0.1:9222)
	Timeout    time.Duration // Limit for each request of the HTTP driver (default 30s)
	MaxRetries int           // How often the HTTP driver repeats a request after an error or a 5xx response (default 0)
}

// NewFerretClient creates a new Ferret FQL client
func NewFerretClient(config FerretConfig) (*FerretClient, error) {
	client := &FerretClient{compiler: compiler.New()}

	if config.Timeout == 0 {
		config.Timeout = 30 * time.Second
	}
	options := []http.Option{
		http.WithTimeout(config.Timeout),
		http.WithMaxRetries(config.MaxRetries + 1), // the driver counts the first request too
	}

	// DOCUMENT and PARSE look up their HTML driver in the context
	client.ctx = drivers.WithContext(context.Background(), ferretHTTPDriver{
		Driver:   http.NewDriver(append(options, http.WithCustomTransport(newUTF8Transport()))...),
		original: http.NewDriver(options...),
	})
	if config.UseCDP {
		client.cdp = cdp.NewDriver()
		client.ctx = drivers.WithContext(client.ctx, client.cdp, drivers.AsDefault())
	}

	return client, nil
}

// ferretHTTPDriver loads pages as UTF-8, whatever their charset is
type ferretHTTPDriver struct {
	*http.Driver
	original *http.Driver
}

// Open loads a page. With a charset option in the query the driver converts the page
// itself, so it must get the original.
func (d ferretHTTPDriver) Open(ctx context.Context, params drivers.Params) (drivers.HTMLPage, error) {
	if params.Charset != "" {
		return d.original.Open(ctx, params)
	}
	return d.Driver.Open(ctx, params)
}

// NewDefaultFerretClient creates a Ferret client with HTTP driver
func NewDefaultFerretClient() (*FerretClient, error) {
	return NewFerretClient(FerretConfig{
		UseCDP: false,
	})
}

// Execute executes a Ferret FQL query
func (f *FerretClient) Execute(query string) ([]byte, error) {
	program, err := f.compiler.Compile(query)
	if err != nil {
		return nil, fmt.Errorf("failed to compile query: %w", err)
	}

	result, err := program.Run(f.ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to execute query: %w", err)
	}

	return result, nil
}

// ExecuteWithParams executes a Ferret FQL query with parameters
func (f *FerretClient) ExecuteWithParams(query string, params map[string]interface{}) ([]byte, error) {
	program, err := f.compiler.Compile(query)
	if err != nil {
		return nil, fmt.Errorf("failed to compile query: %w", err)
	}

	// Convert params to runtime options
	opts := make([]runtime.Option, 0, len(params))
	for k, v := range params {
		k := k
		v := v
		opts = append(opts, runtime.WithParam(k, v))
	}

	result, err := program.Run(f.ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to execute query: %w", err)
	}

	return result, nil
}

// ParseHTML parses HTML content and runs an FQL query in which doc is the parsed page
func (f *FerretClient) ParseHTML(html string, query string) ([]byte, error) {
	fql := fmt.Sprintf(`
		LET doc = PARSE(@html)
		%s
	`, query)

	return f.ExecuteWithParams(fql, map[string]interface{}{"html": html})
}

// LoadDocument loads a document from a URL using FQL
func (f *FerretClient) LoadDocument(url string) ([]byte, error) {
	query := `
		LET doc = DOCUMENT(@url)
		RETURN doc
	`

	return f.ExecuteWithParams(query, map[string]interface{}{"url": url})
}

// ExtractLinks extracts all links from a URL
func (f *FerretClient) ExtractLinks(url string) ([]byte, error) {
	query := `
		LET doc = DOCUMENT(@url)
		LET links = (
			FOR link IN ELEMENTS(doc, "a")
			RETURN link.attributes.href
		)
		RETURN links
	`

	return f.ExecuteWithParams(query, map[string]interface{}{"url": url})
}

// ExtractText extracts text content from elements matching a selector
func (f *FerretClient) ExtractText(url, selector string) ([]byte, error) {
	query := `
		LET doc = DOCUMENT(@url)
		LET texts = (
			FOR el IN ELEMENTS(doc, @selector)
			RETURN el.innerText
		)
		RETURN texts
	`

	return f.ExecuteWithParams(query, map[string]interface{}{"url": url, "selector": selector})
}

// ExtractAttributes extracts specific attributes from elements
func (f *FerretClient) ExtractAttributes(url, selector, attribute string) ([]byte, error) {
	query := `
		LET doc = DOCUMENT(@url)
		LET attrs = (
			FOR el IN ELEMENTS(doc, @selector)
			RETURN el.attributes[@attribute]
		)
		RETURN attrs
	`

	return f.ExecuteWithParams(query, map[string]interface{}{
		"url":       url,
		"selector":  selector,
		"attribute": attribute,
	})
}

// ScrapeTable scrapes a table from a URL
func (f *FerretClient) ScrapeTable(url, tableSelector string) ([]byte, error) {
	query := `
		LET doc = DOCUMENT(@url)
		LET table = ELEMENT(doc, @selector)
		LET rows = (
			FOR row IN ELEMENTS(table, "tr")
			LET cells = (
				FOR cell IN ELEMENTS(row, "td, th")
				RETURN cell.innerText
			)
			RETURN cells
		)
		RETURN rows
	`

	return f.ExecuteWithParams(query, map[string]interface{}{"url": url, "selector": tableSelector})
}

// ExampleExtractArticles demonstrates extracting articles from a news site
func (f *FerretClient) ExampleExtractArticles(url string) ([]byte, error) {
	query := `
		LET doc = DOCUMENT(@url)
		LET articles = (
			FOR article IN ELEMENTS(doc, "article")
			LET title = ELEMENT(article, "h2")
			LET link = ELEMENT(article, "a")
			LET summary = ELEMENT(article, "p")
			
			RETURN {
				title: title.innerText,
				url: link.attributes.href,
				summary: summary.innerText
			}
		)
		RETURN articles
	`

	return f.ExecuteWithParams(query, map[string]interface{}{"url": url})
}

// ExampleExtractProducts demonstrates extracting products from an e-commerce site
func (f *FerretClient) ExampleExtractProducts(url string) ([]byte, error) {
	query := `
		LET doc = DOCUMENT(@url)
		LET products = (
			FOR product IN ELEMENTS(doc, ".product")
			LET name = ELEMENT(product, ".product-name")
			LET price = ELEMENT(product, ".product-price")
			LET image = ELEMENT(product, ".product-image img")
			
			RETURN {
				name: name.innerText,
				price: price.innerText,
				imageUrl: image.attributes.src
			}
		)
		RETURN products
	`

	return f.ExecuteWithParams(query, map[string]interface{}{"url": url})
}

// GetCompiler returns the underlying Ferret compiler for advanced operations
func (f *FerretClient) GetCompiler() *compiler.Compiler {
	return f.compiler
}

// Close closes the Ferret client
func (f *FerretClient) Close() error {
	// Only the CDP driver keeps a connection open
	if f.cdp != nil {
		return f.cdp.Close()
	}
	return nil
}

// Note: The following functions require CDP driver and may not work in all environments
// They are kept for reference but users should use the standard Execute methods with FQL

// RegisterDriver is a helper to register custom drivers (advanced usage)
func (f *FerretClient) RegisterDriver(name string, driver drivers.Driver) {
	// This is a placeholder - actual implementation depends on Ferret version
	// Users should refer to Ferret documentation for driver registration
}
