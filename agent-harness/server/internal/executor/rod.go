package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	"github.com/xingyuOrxiaoli/StarAgent/internal/contract"
)

// Executor is the interface the Agent Loop uses; adapters can be rod / WebView / extension.
type Executor interface {
	Snapshot(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error)
	Act(ctx context.Context, action contract.Action, taskID, sessionID string) (*contract.PageSnapshot, error)
}

// extractJS returns a compact structured view of the page for the model.
// It deliberately avoids returning raw HTML or password field values.
const extractJS = `() => {
  const nodes = Array.from(document.querySelectorAll('input,button,a,select,textarea,[role=button],[role=link],[role=textbox],[role=checkbox]'));
  const els = nodes.slice(0, 200).map((el, i) => {
    const tag = el.tagName ? el.tagName.toLowerCase() : '';
    const role = el.getAttribute('role') || (tag === 'input' ? (el.type === 'checkbox' ? 'checkbox' : 'textbox') : tag);
    const name = el.getAttribute('aria-label') || el.getAttribute('placeholder') || (el.innerText || '').trim().slice(0, 80) || el.id || '';
    const isPwd = tag === 'input' && (el.type === 'password' || /pass|pwd|secret|token/i.test(name));
    const r = el.getBoundingClientRect ? el.getBoundingClientRect() : null;
    return {
      dom_path: tag + '#' + (el.id || ('idx:' + i)),
      role: role,
      name: name,
      tag: tag,
      value: isPwd ? '' : (el.value || '').slice(0, 200),
      interactive: true,
      checked: !!el.checked,
      rect: r ? {x: Math.round(r.x), y: Math.round(r.y), w: Math.round(r.width), h: Math.round(r.height)} : null
    };
  });
  return {
    url: location.href,
    title: document.title || '',
    elements: els,
    visible_text: (document.body ? document.body.innerText : '').slice(0, 4000)
  };
}`

// RodDriver drives one controlled Chromium tab via go-rod/rod.
type RodDriver struct {
	page *rod.Page
	last *contract.PageSnapshot
}

// NewRodDriver wraps an existing rod page.
func NewRodDriver(page *rod.Page) *RodDriver { return &RodDriver{page: page} }

// Navigate loads startURL on this tab and waits for the load event.
func (d *RodDriver) Navigate(ctx context.Context, rawURL string) error {
	url, err := NormalizeURL(rawURL)
	if err != nil {
		return err
	}
	page := d.page.Context(ctx)
	if err := page.Navigate(url); err != nil {
		return fmt.Errorf("navigate: %w", err)
	}
	page.WaitLoad()
	d.last = nil
	return nil
}

// EnsureSnapshot initializes the ref table once per bound tab.
func (d *RodDriver) EnsureSnapshot(ctx context.Context, taskID, sessionID string) error {
	if d.last != nil {
		return nil
	}
	_, err := d.Snapshot(ctx, taskID, sessionID)
	return err
}

// Close releases the underlying tab.
func (d *RodDriver) Close() error { return d.page.Close() }

func (d *RodDriver) Snapshot(ctx context.Context, taskID, sessionID string) (*contract.PageSnapshot, error) {
	page := d.page.Context(ctx)
	res, err := page.Eval(extractJS)
	if err != nil {
		return nil, fmt.Errorf("evaluate snapshot: %w", err)
	}
	var raw RawPage
	if err := json.Unmarshal([]byte(res.Value.Str()), &raw); err != nil {
		return nil, fmt.Errorf("decode snapshot: %w", err)
	}
	d.last = BuildSnapshot(raw, taskID, sessionID)
	return d.last, nil
}

// Act validates the action, executes it by stable ref (never coordinates), then re-snapshots.
func (d *RodDriver) Act(ctx context.Context, action contract.Action, taskID, sessionID string) (*contract.PageSnapshot, error) {
	if err := contract.ValidateAction(action); err != nil {
		return nil, &contract.ToolError{Class: contract.ErrNonRetryable, Code: "INVALID_ACTION", Message: err.Error()}
	}
	page := d.page.Context(ctx)
	switch action.Type {
	case contract.ActionGoto:
		if err := page.Navigate(action.URL); err != nil {
			return nil, &contract.ToolError{Class: contract.ErrRetryable, Code: "NAVIGATE_FAILED", Message: err.Error()}
		}
		page.WaitLoad()
	case contract.ActionClick, contract.ActionFill, contract.ActionSelect:
		el, ok := FindByRef(d.last, action.Ref)
		if !ok {
			return nil, &contract.ToolError{Class: contract.ErrRetryable, Code: "STALE_REF", Message: "ref not found in last snapshot; re-observe"}
		}
		selector := el.DOMPath
		dom, err := page.Element(selector)
		if err != nil {
			return nil, &contract.ToolError{Class: contract.ErrRetryable, Code: "ELEMENT_GONE", Message: err.Error()}
		}
		switch action.Type {
		case contract.ActionClick:
			if err := dom.Click(proto.InputMouseButtonLeft, 1); err != nil {
				return nil, &contract.ToolError{Class: contract.ErrRetryable, Code: "CLICK_FAILED", Message: err.Error()}
			}
		case contract.ActionFill:
			if err := dom.Input(action.Value); err != nil {
				return nil, &contract.ToolError{Class: contract.ErrRetryable, Code: "FILL_FAILED", Message: err.Error()}
			}
		case contract.ActionSelect:
			_, err := dom.Eval(`(val) => { this.value = val; this.dispatchEvent(new Event('change', {bubbles: true})); return this.value; }`, action.Value)
			if err != nil {
				return nil, &contract.ToolError{Class: contract.ErrRetryable, Code: "SELECT_FAILED", Message: err.Error()}
			}
		}
	case contract.ActionScroll:
		// reserved for V2 viewport scrolling
	}
	// Re-snapshot is mandatory: click success != field value actually written.
	return d.Snapshot(ctx, taskID, sessionID)
}

// NewPool launches a local headless Chromium and pre-warms size idle tabs.
func NewPool(size int) (*Pool, error) {
	if size <= 0 {
		size = 1
	}
	b := rod.New()
	if err := b.Connect(); err != nil {
		return nil, fmt.Errorf("connect controlled Chromium: %w", err)
	}
	factory := func() (Driver, error) {
		page, err := b.Page(proto.TargetCreateTarget{})
		if err != nil {
			return nil, err
		}
		return NewRodDriver(page), nil
	}
	return NewPoolWithFactory(size, factory, func() { _ = b.Close() }), nil
}

var _ Driver = (*RodDriver)(nil)

// NormalizeURL blocks dangerous schemes before any goto.
func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "https://") && !strings.HasPrefix(raw, "http://") {
		return "", fmt.Errorf("only http(s) URLs allowed")
	}
	return raw, nil
}
