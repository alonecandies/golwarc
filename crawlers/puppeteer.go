package crawlers

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// PuppeteerClient wraps chromedp (Chrome DevTools Protocol) operations
// Provides a Puppeteer-like API for Go
type PuppeteerClient struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// PuppeteerConfig holds Puppeteer client configuration
type PuppeteerConfig struct {
	Headless bool
	Timeout  time.Duration
	ExecPath string // Chrome or Chromium binary; empty searches the usual install locations
}

// NewPuppeteerClient creates a new chromedp-based client (Puppeteer-like)
func NewPuppeteerClient(config PuppeteerConfig) (*PuppeteerClient, error) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", config.Headless),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-dev-shm-usage", true),
	)
	if config.ExecPath != "" {
		opts = append(opts, chromedp.ExecPath(config.ExecPath))
	}

	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancelBrowser := chromedp.NewContext(allocCtx)

	cancelTimeout := context.CancelFunc(func() {})
	if config.Timeout > 0 {
		ctx, cancelTimeout = context.WithTimeout(ctx, config.Timeout)
	}

	return &PuppeteerClient{
		ctx: ctx,
		// cancelBrowser waits for the browser to exit, but only may be called once.
		cancel: sync.OnceFunc(func() {
			cancelBrowser()
			cancelTimeout()
			cancelAlloc()
		}),
	}, nil
}

// NewDefaultPuppeteerClient creates a Puppeteer client with default settings
func NewDefaultPuppeteerClient() (*PuppeteerClient, error) {
	return NewPuppeteerClient(PuppeteerConfig{
		Headless: true,
		Timeout:  30 * time.Second,
	})
}

// Navigate navigates to a URL
func (p *PuppeteerClient) Navigate(url string) error {
	return chromedp.Run(p.ctx, chromedp.Navigate(url))
}

// Click clicks an element
func (p *PuppeteerClient) Click(selector string) error {
	return chromedp.Run(p.ctx, chromedp.Click(selector))
}

// SendKeys sends keys to an element
func (p *PuppeteerClient) SendKeys(selector, keys string) error {
	return chromedp.Run(p.ctx, chromedp.SendKeys(selector, keys))
}

// SetValue sets the value of an input element
func (p *PuppeteerClient) SetValue(selector, value string) error {
	return chromedp.Run(p.ctx, setValue(selector, value))
}

// Clear clears an input element
func (p *PuppeteerClient) Clear(selector string) error {
	return chromedp.Run(p.ctx, setValue(selector, ""))
}

// setValueJS uses the setter of the element's type. React puts a setter of its own on
// the element, and ignores the events if that one has seen the value before. chromedp
// leaves an empty string out of the arguments.
const setValueJS = `function(value = '') {
	if (!('value' in this)) throw new Error('not a form field');
	const set = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(this), 'value')?.set;
	if (set) set.call(this, value); else this.value = value;
	this.dispatchEvent(new Event('input', {bubbles: true}));
	this.dispatchEvent(new Event('change', {bubbles: true}));
	return this.value;
}`

// setValue sets the value of a form field. chromedp.Clear leaves typed text in place,
// and chromedp.SetValue goes unnoticed by React.
func setValue(selector, value string) chromedp.Action {
	return chromedp.QueryAfter(selector, func(ctx context.Context, _ runtime.ExecutionContextID, nodes ...*cdp.Node) error {
		if len(nodes) == 0 {
			return fmt.Errorf("selector %q did not match a form field", selector)
		}
		object, err := dom.ResolveNode().WithNodeID(nodes[0].NodeID).Do(ctx)
		if err != nil {
			return err
		}
		defer func() {
			_ = runtime.ReleaseObject(object.ObjectID).Do(ctx) // Error intentionally ignored, the page may be gone
		}()

		var got string
		err = chromedp.CallFunctionOn(setValueJS, &got, func(params *runtime.CallFunctionOnParams) *runtime.CallFunctionOnParams {
			return params.WithObjectID(object.ObjectID)
		}, value).Do(ctx)
		// A field that cannot be empty, such as a range, goes back to its default
		if err == nil && got != value && value != "" {
			err = fmt.Errorf("could not set the value of selector %q", selector)
		}
		return err
	})
}

// Evaluate executes JavaScript code
func (p *PuppeteerClient) Evaluate(script string, res interface{}) error {
	return chromedp.Run(p.ctx, chromedp.Evaluate(script, res))
}

// EvaluateWithArgs executes JavaScript with arguments. A script that gets any has to be
// a function, such as `(a, b) => a + b`, and is called with them.
func (p *PuppeteerClient) EvaluateWithArgs(script string, res interface{}, args ...interface{}) error {
	if len(args) > 0 {
		// Written into the script, because chromedp leaves empty values out of its arguments
		values, err := json.Marshal(args)
		if err != nil {
			return err
		}
		script = fmt.Sprintf("(%s\n)(...%s)", script, values)
	}
	return p.Evaluate(script, res)
}

// Screenshot takes a screenshot and saves it to a file
func (p *PuppeteerClient) Screenshot(path string) error {
	var buf []byte
	if err := chromedp.Run(p.ctx, chromedp.CaptureScreenshot(&buf)); err != nil {
		return err
	}

	// Save to file if path is provided
	if path != "" {
		return os.WriteFile(path, buf, 0o644)
	}

	return nil
}

// ScreenshotBytes takes a screenshot and returns bytes
func (p *PuppeteerClient) ScreenshotBytes() ([]byte, error) {
	var buf []byte
	err := chromedp.Run(p.ctx, chromedp.CaptureScreenshot(&buf))
	return buf, err
}

// FullScreenshot takes a full page screenshot
func (p *PuppeteerClient) FullScreenshot() ([]byte, error) {
	var buf []byte
	err := chromedp.Run(p.ctx, chromedp.FullScreenshot(&buf, 100))
	return buf, err
}

// GetHTML gets the HTML content of an element
func (p *PuppeteerClient) GetHTML(selector string) (string, error) {
	var html string
	err := chromedp.Run(p.ctx, chromedp.OuterHTML(selector, &html))
	return html, err
}

// GetInnerHTML gets the inner HTML of an element
func (p *PuppeteerClient) GetInnerHTML(selector string) (string, error) {
	var html string
	err := chromedp.Run(p.ctx, chromedp.InnerHTML(selector, &html))
	return html, err
}

// GetText gets the text content of an element
func (p *PuppeteerClient) GetText(selector string) (string, error) {
	var text string
	err := chromedp.Run(p.ctx, chromedp.Text(selector, &text))
	return text, err
}

// GetAttribute gets an attribute value from an element
func (p *PuppeteerClient) GetAttribute(selector, attribute string) (string, error) {
	var value string
	err := chromedp.Run(p.ctx, chromedp.AttributeValue(selector, attribute, &value, nil))
	return value, err
}

// WaitVisible waits for an element to be visible
func (p *PuppeteerClient) WaitVisible(selector string) error {
	return chromedp.Run(p.ctx, chromedp.WaitVisible(selector))
}

// WaitReady waits for an element to be ready
func (p *PuppeteerClient) WaitReady(selector string) error {
	return chromedp.Run(p.ctx, chromedp.WaitReady(selector))
}

// WaitNotPresent waits for an element to be not present
func (p *PuppeteerClient) WaitNotPresent(selector string) error {
	return chromedp.Run(p.ctx, chromedp.WaitNotPresent(selector))
}

// Sleep waits for a specified duration
func (p *PuppeteerClient) Sleep(duration time.Duration) error {
	return chromedp.Run(p.ctx, chromedp.Sleep(duration))
}

// SetViewport sets the viewport size
func (p *PuppeteerClient) SetViewport(width, height int64) error {
	return chromedp.Run(p.ctx, chromedp.EmulateViewport(width, height))
}

// GetTitle gets the page title
func (p *PuppeteerClient) GetTitle() (string, error) {
	var title string
	err := chromedp.Run(p.ctx, chromedp.Title(&title))
	return title, err
}

// GetLocation gets the current URL
func (p *PuppeteerClient) GetLocation() (string, error) {
	var url string
	err := chromedp.Run(p.ctx, chromedp.Location(&url))
	return url, err
}

// Reload reloads the current page
func (p *PuppeteerClient) Reload() error {
	return chromedp.Run(p.ctx, chromedp.Reload())
}

// ScrollTo scrolls to an element
func (p *PuppeteerClient) ScrollTo(selector string) error {
	return chromedp.Run(p.ctx, chromedp.ScrollIntoView(selector))
}

// Submit submits a form
func (p *PuppeteerClient) Submit(selector string) error {
	return chromedp.Run(p.ctx, chromedp.Submit(selector))
}

// Focus focuses on an element
func (p *PuppeteerClient) Focus(selector string) error {
	return chromedp.Run(p.ctx, chromedp.Focus(selector))
}

// Blur removes focus from an element
func (p *PuppeteerClient) Blur(selector string) error {
	return chromedp.Run(p.ctx, chromedp.Blur(selector))
}

// QuerySelectorAll returns multiple elements matching selector
func (p *PuppeteerClient) QuerySelectorAll(selector string) ([]string, error) {
	var nodes []string
	quoted, err := json.Marshal(selector) // a JavaScript string literal
	if err != nil {
		return nil, err
	}
	script := fmt.Sprintf(`
		Array.from(document.querySelectorAll(%s)).map(el => el.outerHTML)
	`, quoted)
	err = chromedp.Run(p.ctx, chromedp.Evaluate(script, &nodes))
	return nodes, err
}

// AddCookie adds a cookie. An empty domain stands for the site of the current page.
func (p *PuppeteerClient) AddCookie(name, value, domain string) error {
	cookie := network.SetCookie(name, value).WithDomain(domain).WithPath("/")
	if domain == "" {
		page, err := p.GetLocation()
		if err != nil {
			return err
		}
		cookie = cookie.WithURL(page)
	}
	return chromedp.Run(p.ctx, cookie)
}

// Close closes the browser and waits for it to exit
func (p *PuppeteerClient) Close() error {
	p.cancel()
	return nil
}

// Run executes a chromedp action
func (p *PuppeteerClient) Run(actions ...chromedp.Action) error {
	return chromedp.Run(p.ctx, actions...)
}

// GetContext returns the context for advanced operations
func (p *PuppeteerClient) GetContext() context.Context {
	return p.ctx
}
