package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type jsViewportReport struct {
	LargeFit struct {
		StepCount      int     `json:"stepCount"`
		VisibleCount   int     `json:"visibleCount"`
		Scale          float64 `json:"scale"`
		ZoomLabel      string  `json:"zoomLabel"`
		ZoomFar        bool    `json:"zoomFar"`
		ControlsHidden bool    `json:"controlsHidden"`
		SVGWidthAttr   string  `json:"svgWidthAttr"`
		SVGHeightAttr  string  `json:"svgHeightAttr"`
		MinScreenX     float64 `json:"minScreenX"`
		MaxScreenX     float64 `json:"maxScreenX"`
		MinScreenY     float64 `json:"minScreenY"`
		MaxScreenY     float64 `json:"maxScreenY"`
	} `json:"largeFit"`
	SmallFit struct {
		Scale        float64 `json:"scale"`
		ZoomLabel    string  `json:"zoomLabel"`
		ZoomFar      bool    `json:"zoomFar"`
		VisibleCount int     `json:"visibleCount"`
	} `json:"smallFit"`
	WheelZoom struct {
		ScaleBefore float64 `json:"scaleBefore"`
		ScaleAfter  float64 `json:"scaleAfter"`
		AnchorDX    float64 `json:"anchorDX"`
		AnchorDY    float64 `json:"anchorDY"`
		PinchScale  float64 `json:"pinchScale"`
	} `json:"wheelZoom"`
	Buttons struct {
		AfterZoomIn  float64 `json:"afterZoomIn"`
		AfterZoomOut float64 `json:"afterZoomOut"`
		AfterReset   float64 `json:"afterReset"`
		ResetLabel   string  `json:"resetLabel"`
		ResetZoomFar bool    `json:"resetZoomFar"`
		AfterFit     float64 `json:"afterFit"`
	} `json:"buttons"`
	Keyboard struct {
		AfterPlus   float64 `json:"afterPlus"`
		AfterMinus  float64 `json:"afterMinus"`
		AfterOne    float64 `json:"afterOne"`
		AfterZero   float64 `json:"afterZero"`
		ClosedOnEsc bool    `json:"closedOnEsc"`
	} `json:"keyboard"`
	DragAndClick struct {
		TXDelta              float64 `json:"txDelta"`
		TYDelta              float64 `json:"tyDelta"`
		DetailHiddenOnDrag   bool    `json:"detailHiddenOnDrag"`
		DetailHiddenOnTap    bool    `json:"detailHiddenOnTap"`
		DetailAddress        string  `json:"detailAddress"`
		PointerDownPrevented bool    `json:"pointerDownPrevented"`
		MouseDownPrevented   bool    `json:"mouseDownPrevented"`
		SelectStartPrevented bool    `json:"selectStartPrevented"`
		DragStartPrevented   bool    `json:"dragStartPrevented"`
		ControlDownPrevented bool    `json:"controlDownPrevented"`
		BodyDraggingDuring   bool    `json:"bodyDraggingDuring"`
		BodyDraggingAfter    bool    `json:"bodyDraggingAfter"`
		ZoomLabelWritesOnPan int     `json:"zoomLabelWritesOnPan"`
		CardStrokeAtFit      string  `json:"cardStrokeAtFit"`
		CardStrokeAtReset    string  `json:"cardStrokeAtReset"`
	} `json:"dragAndClick"`
	Resize struct {
		ScaleBefore float64 `json:"scaleBefore"`
		ScaleAfter  float64 `json:"scaleAfter"`
	} `json:"resize"`
	Reconnect struct {
		ScalePreserved float64 `json:"scalePreserved"`
		ScaleBefore    float64 `json:"scaleBefore"`
		TXPreserved    float64 `json:"txPreserved"`
		TXBefore       float64 `json:"txBefore"`
	} `json:"reconnect"`
	Empty struct {
		Status         string `json:"status"`
		ControlsHidden bool   `json:"controlsHidden"`
	} `json:"empty"`
}

func runAppJS(t *testing.T, script string) []byte {
	t.Helper()
	dir := t.TempDir()
	runner := filepath.Join(dir, "runner.js")
	require.NoError(t, os.WriteFile(runner, []byte(script), 0o600))

	if bin, err := exec.LookPath("node"); err == nil {
		out, err := exec.Command(bin, runner).CombinedOutput()
		require.NoError(t, err, "node failed: %s", string(out))
		return out
	}
	if bin, err := exec.LookPath("deno"); err == nil {
		out, err := exec.Command(bin, "run", "--allow-read", runner).CombinedOutput()
		require.NoError(t, err, "deno failed: %s", string(out))
		return out
	}
	t.Skip("neither node nor deno is installed")
	return nil
}

func TestAppViewportFitsZoomsAndPans(t *testing.T) {
	dagrePath, err := filepath.Abs("assets/dagre.min.js")
	require.NoError(t, err)
	appPath, err := filepath.Abs("assets/app.js")
	require.NoError(t, err)

	harness := fmt.Sprintf(appViewportTestJS, dagrePath, appPath)
	raw := runAppJS(t, harness)

	var got jsViewportReport
	require.NoError(t, json.Unmarshal(raw, &got), "raw output: %s", string(raw))

	assert.Equal(t, 159, got.LargeFit.StepCount)
	assert.Equal(t, 159, got.LargeFit.VisibleCount,
		"all 159 steps must fit inside the initial viewport")
	assert.Less(t, got.LargeFit.Scale, 1.0)
	assert.Greater(t, got.LargeFit.Scale, 0.01)
	assert.NotEqual(t, "", got.LargeFit.ZoomLabel)
	assert.True(t, got.LargeFit.ZoomFar)
	assert.False(t, got.LargeFit.ControlsHidden)
	assert.Empty(t, got.LargeFit.SVGWidthAttr,
		"svg should size via CSS instead of giant pixel width")
	assert.Empty(t, got.LargeFit.SVGHeightAttr,
		"svg should size via CSS instead of giant pixel height")
	assert.GreaterOrEqual(t, got.LargeFit.MinScreenX, 0.0)
	assert.LessOrEqual(t, got.LargeFit.MaxScreenX, 1440.0)
	assert.GreaterOrEqual(t, got.LargeFit.MinScreenY, 0.0)
	assert.LessOrEqual(t, got.LargeFit.MaxScreenY, 855.0)

	assert.InDelta(t, 1.0, got.SmallFit.Scale, 1e-6,
		"small graphs should render at 100%% without upscaling")
	assert.Equal(t, "100%", got.SmallFit.ZoomLabel)
	assert.False(t, got.SmallFit.ZoomFar)
	assert.Equal(t, 2, got.SmallFit.VisibleCount)

	assert.Greater(t, got.WheelZoom.ScaleAfter, got.WheelZoom.ScaleBefore)
	assert.InDelta(t, 0.0, got.WheelZoom.AnchorDX, 0.5,
		"wheel zoom should keep the point under the cursor fixed")
	assert.InDelta(t, 0.0, got.WheelZoom.AnchorDY, 0.5,
		"wheel zoom should keep the point under the cursor fixed")
	assert.Greater(t, got.WheelZoom.PinchScale, got.WheelZoom.ScaleAfter)

	assert.Greater(t, got.Buttons.AfterZoomIn, got.LargeFit.Scale)
	assert.Less(t, got.Buttons.AfterZoomOut, got.Buttons.AfterZoomIn)
	assert.InDelta(t, 1.0, got.Buttons.AfterReset, 1e-6)
	assert.Equal(t, "100%", got.Buttons.ResetLabel)
	assert.False(t, got.Buttons.ResetZoomFar)
	assert.InDelta(t, got.LargeFit.Scale, got.Buttons.AfterFit, 1e-4)

	assert.Greater(t, got.Keyboard.AfterPlus, got.LargeFit.Scale)
	assert.Less(t, got.Keyboard.AfterMinus, got.Keyboard.AfterPlus)
	assert.InDelta(t, 1.0, got.Keyboard.AfterOne, 1e-6)
	assert.InDelta(t, got.LargeFit.Scale, got.Keyboard.AfterZero, 1e-4)
	assert.True(t, got.Keyboard.ClosedOnEsc)

	assert.InDelta(t, 120.0, got.DragAndClick.TXDelta, 0.5)
	assert.InDelta(t, -80.0, got.DragAndClick.TYDelta, 0.5)
	assert.True(t, got.DragAndClick.DetailHiddenOnDrag,
		"dragging should pan without opening the detail panel")
	assert.False(t, got.DragAndClick.DetailHiddenOnTap,
		"clicking a card should still open the detail panel")
	assert.Equal(t, "library-config.aws", got.DragAndClick.DetailAddress)
	assert.True(t, got.DragAndClick.PointerDownPrevented,
		"pointerdown on graph pane must prevent native highlight")
	assert.True(t, got.DragAndClick.MouseDownPrevented,
		"mousedown on graph pane must prevent native highlight")
	assert.True(t, got.DragAndClick.SelectStartPrevented,
		"selectstart on graph pane must be prevented")
	assert.True(t, got.DragAndClick.DragStartPrevented,
		"dragstart on graph pane must be prevented")
	assert.False(t, got.DragAndClick.ControlDownPrevented,
		"toolbar button pointerdown must not be prevented")
	assert.True(t, got.DragAndClick.BodyDraggingDuring)
	assert.False(t, got.DragAndClick.BodyDraggingAfter)
	assert.Equal(t, 0, got.DragAndClick.ZoomLabelWritesOnPan,
		"panning should not rewrite the zoom label DOM")
	assert.NotEmpty(t, got.DragAndClick.CardStrokeAtFit)
	assert.Equal(t, "1.2", got.DragAndClick.CardStrokeAtReset)

	assert.Less(t, got.Resize.ScaleAfter, got.Resize.ScaleBefore,
		"resizing a fitted pane smaller should refit the graph")

	assert.InDelta(t, got.Reconnect.ScaleBefore, got.Reconnect.ScalePreserved, 1e-6,
		"reconnect should keep the user zoom level")
	assert.InDelta(t, got.Reconnect.TXBefore, got.Reconnect.TXPreserved, 1e-6,
		"reconnect should keep the user pan offset")

	assert.Equal(t, "nothing to do", got.Empty.Status)
	assert.True(t, got.Empty.ControlsHidden)
}

func TestIndexIncludesViewportControls(t *testing.T) {
	page, err := assetsFS.ReadFile("assets/index.html")
	require.NoError(t, err)
	text := string(page)
	for _, id := range []string{"controls", "zoom-out", "zoom-reset", "zoom-in", "zoom-fit"} {
		assert.Contains(t, text, `id="`+id+`"`)
	}
}

func TestStyleDisablesWebkitHighlightAndNonScalingStroke(t *testing.T) {
	css, err := assetsFS.ReadFile("assets/style.css")
	require.NoError(t, err)
	text := string(css)
	assert.Contains(t, text, "-webkit-user-select: none;")
	assert.Contains(t, text, "-webkit-user-drag: none;")
	assert.NotContains(t, text, "non-scaling-stroke")
}

const appViewportTestJS = `
const dagrePath = %q;
const appPath = %q;

function readText(p) {
  if (typeof Deno !== 'undefined') return Deno.readTextFileSync(p);
  return require('fs').readFileSync(p, 'utf8');
}

function makeClassList() {
  const set = new Set();
  return {
    add(...cs) { cs.forEach((c) => set.add(c)); },
    remove(...cs) { cs.forEach((c) => set.delete(c)); },
    toggle(c, force) {
      if (force === undefined) {
        if (set.has(c)) { set.delete(c); return false; }
        set.add(c); return true;
      }
      if (force) set.add(c); else set.delete(c);
      return !!force;
    },
    contains(c) { return set.has(c); },
  };
}

function makeEl(tag, id) {
  const attrs = {};
  const styles = {};
  const listeners = new Map();
  const children = [];
  const el = {
    tag,
    id: id || '',
    attrs,
    children,
    parentNode: null,
    hidden: false,
    className: '',
    clientWidth: 0,
    clientHeight: 0,
    _text: '',
    _textWrites: 0,
    style: {
      setProperty(k, v) { styles[k] = String(v); },
      getPropertyValue(k) { return styles[k] || ''; },
    },
    get textContent() { return this._text; },
    set textContent(v) {
      this._textWrites++;
      this._text = String(v);
      if (v === '') this.children.length = 0;
    },
    setAttribute(k, v) {
      this.attrs[k] = String(v);
      if (k === 'id') this.id = String(v);
    },
    getAttribute(k) { return this.attrs[k] || ''; },
    removeAttribute(k) { delete this.attrs[k]; },
    appendChild(c) {
      c.parentNode = this;
      this.children.push(c);
      return c;
    },
    addEventListener(type, fn, opts) {
      const cap = typeof opts === 'boolean' ? opts : !!(opts && opts.capture);
      const key = type + (cap ? ':cap' : '');
      if (!listeners.has(key)) listeners.set(key, []);
      listeners.get(key).push(fn);
    },
    dispatch(type, ev = {}) {
      ev.type = type;
      ev.target = ev.target || this;
      ev.preventDefault = ev.preventDefault || (() => { ev.defaultPrevented = true; });
      ev.stopPropagation = ev.stopPropagation || (() => { ev._stopped = true; });
      const chain = [];
      for (let cur = this; cur; cur = cur.parentNode) chain.push(cur);
      for (let i = chain.length - 1; i >= 0; i--) {
        for (const fn of chain[i]._listeners(type + ':cap')) {
          fn(ev);
          if (ev._stopped) return ev;
        }
      }
      for (let i = 0; i < chain.length; i++) {
        for (const fn of chain[i]._listeners(type)) {
          fn(ev);
          if (ev._stopped) return ev;
        }
      }
      return ev;
    },
    _listeners(key) { return listeners.get(key) || []; },
    getBoundingClientRect() {
      return { left: 0, top: 0, width: this.clientWidth, height: this.clientHeight };
    },
    setPointerCapture() {},
    releasePointerCapture() {},
    closest(sel) {
      for (let cur = this; cur; cur = cur.parentNode) {
        if (sel.startsWith('#') && cur.id === sel.slice(1)) return cur;
        if (sel.startsWith('.') && (
          cur.classList.contains(sel.slice(1)) ||
          (cur.attrs.class || '').split(/\s+/).includes(sel.slice(1))
        )) return cur;
      }
      return null;
    },
  };
  el.classList = makeClassList();
  return el;
}

const byId = new Map();
for (const id of [
  'title', 'status', 'graph-pane', 'graph', 'controls',
  'zoom-out', 'zoom-reset', 'zoom-in', 'zoom-fit',
  'detail', 'detail-close',
  'detail-address', 'detail-kind', 'detail-category',
  'detail-import-alias', 'detail-library-path', 'detail-export-kind',
  'detail-name', 'detail-parent', 'detail-decision',
  'detail-state', 'detail-elapsed', 'detail-error',
]) {
  byId.set(id, makeEl('div', id));
}
const pane = byId.get('graph-pane');
pane.clientWidth = 1440;
pane.clientHeight = 855;
pane.appendChild(byId.get('graph'));
const controls = byId.get('controls');
controls.hidden = true;
pane.appendChild(controls);
for (const id of ['zoom-out', 'zoom-reset', 'zoom-in', 'zoom-fit']) {
  controls.appendChild(byId.get(id));
}

const winListeners = new Map();
globalThis.window = globalThis;
globalThis.addEventListener = (type, fn) => {
  if (!winListeners.has(type)) winListeners.set(type, []);
  winListeners.get(type).push(fn);
};
function dispatchWin(type, ev = {}) {
  ev.type = type;
  ev.preventDefault = ev.preventDefault || (() => { ev.defaultPrevented = true; });
  for (const fn of winListeners.get(type) || []) fn(ev);
}
let resizeCb = null;
globalThis.ResizeObserver = class {
  constructor(cb) { resizeCb = cb; }
  observe() {}
};
const body = makeEl('body', '');
globalThis.document = {
  body,
  activeElement: null,
  getElementById(id) { return byId.get(id) || null; },
  createElementNS(_ns, tag) { return makeEl(tag, ''); },
};
let lastES = null;
globalThis.EventSource = class {
  constructor(url) { this.url = url; lastES = this; }
  close() {}
};
globalThis.setInterval = () => 1;
globalThis.clearInterval = () => {};

(0, eval)(readText(dagrePath));
(0, eval)(readText(appPath));

function parseTransform(tr) {
  const m = (tr || '').match(
    /translate\(([^,]+),([^)]+)\)\s*scale\(([^)]+)\)/
  );
  if (!m) return { tx: 0, ty: 0, scale: 1 };
  return { tx: Number(m[1]), ty: Number(m[2]), scale: Number(m[3]) };
}

function findViewport(svg) {
  for (const c of svg.children) {
    if (c.id === 'viewport') return c;
  }
  return null;
}

function stepCards(svg) {
  const vp = findViewport(svg);
  const root = vp || svg;
  return root.children.filter((c) => (c.attrs.class || '').split(/\s+/).includes('step'));
}

function cardTranslate(c) {
  const m = (c.attrs.transform || '').match(/translate\(([^,]+),([^)]+)\)/);
  return { x: Number(m[1]), y: Number(m[2]) };
}

function buildClusterSteps() {
  const steps = [];
  steps.push({
    address: 'library-config.aws',
    'node-kind': 'library-config',
    decision: 'eval',
    category: 'library-config',
    'import-alias': 'aws',
    name: 'aws',
  });
  steps.push({
    address: 'resource.vpc',
    'node-kind': 'resource',
    composite: true,
    decision: 'create',
    'depends-on': ['library-config.aws'],
    category: 'resource',
    'import-alias': 'aws',
    kind: 'vpc',
    name: 'vpc',
  });
  for (let i = 0; i < 6; i++) {
    steps.push({
      address: "resource.vpc/resource.subnet['az" + i + "']",
      'node-kind': 'resource',
      decision: 'create',
      'depends-on': ['library-config.aws', 'resource.vpc'],
      category: 'resource',
      'import-alias': 'aws',
      kind: 'subnet',
      name: "subnet['az" + i + "']",
      parent: 'resource.vpc',
    });
  }
  steps.push({
    address: 'resource.eks',
    'node-kind': 'resource',
    composite: true,
    decision: 'create',
    'depends-on': [
      'library-config.aws', 'resource.vpc',
      "resource.vpc/resource.subnet['az0']",
      "resource.vpc/resource.subnet['az1']",
    ],
    category: 'resource',
    'import-alias': 'aws',
    kind: 'eks',
    name: 'eks',
  });
  steps.push({
    address: 'library-config.k8s',
    'node-kind': 'library-config',
    decision: 'eval',
    'depends-on': ['resource.eks'],
    category: 'library-config',
    'import-alias': 'k8s',
    name: 'k8s',
  });
  for (let i = 0; i < 149; i++) {
    steps.push({
      address: "resource.eks/resource.manifest['item-" + i + "']",
      'node-kind': 'resource',
      decision: 'create',
      'depends-on': ['library-config.k8s', 'resource.eks'],
      category: 'resource',
      'import-alias': 'k8s',
      kind: 'manifest',
      name: "manifest['item-" + i + "']",
      parent: 'resource.eks',
    });
  }
  return steps;
}

const report = {};
const svg = byId.get('graph');
const clusterSteps = buildClusterSteps();

lastES.onmessage({ data: JSON.stringify({
  kind: 'graph', seq: 0, factory: 'cluster', stack: 'stack', steps: clusterSteps,
}) });
const vp1 = findViewport(svg);
const tr1 = parseTransform(vp1 ? vp1.attrs.transform : '');
const cards1 = stepCards(svg);
let minSX = Infinity, maxSX = -Infinity, minSY = Infinity, maxSY = -Infinity;
let vis1 = 0;
for (const c of cards1) {
  const { x, y } = cardTranslate(c);
  const sx0 = x * tr1.scale + tr1.tx;
  const sy0 = y * tr1.scale + tr1.ty;
  const sx1 = (x + 300) * tr1.scale + tr1.tx;
  const sy1 = (y + 52) * tr1.scale + tr1.ty;
  minSX = Math.min(minSX, sx0);
  maxSX = Math.max(maxSX, sx1);
  minSY = Math.min(minSY, sy0);
  maxSY = Math.max(maxSY, sy1);
  if (sx0 >= 0 && sx1 <= 1440 && sy0 >= 0 && sy1 <= 855) vis1++;
}
report.largeFit = {
  stepCount: cards1.length,
  visibleCount: vis1,
  scale: tr1.scale,
  zoomLabel: byId.get('zoom-reset').textContent,
  zoomFar: svg.classList.contains('zoom-far'),
  controlsHidden: controls.hidden,
  svgWidthAttr: svg.getAttribute('width'),
  svgHeightAttr: svg.getAttribute('height'),
  minScreenX: minSX,
  maxScreenX: maxSX,
  minScreenY: minSY,
  maxScreenY: maxSY,
};

const mx = 900, my = 300;
const gxBefore = (mx - tr1.tx) / tr1.scale;
const gyBefore = (my - tr1.ty) / tr1.scale;
pane.dispatch('wheel', {
  deltaY: -120, deltaMode: 0, clientX: mx, clientY: my, ctrlKey: false,
});
const trW = parseTransform(vp1 ? vp1.attrs.transform : '');
const sxAfter = gxBefore * trW.scale + trW.tx;
const syAfter = gyBefore * trW.scale + trW.ty;
pane.dispatch('wheel', {
  deltaY: -30, deltaMode: 0, clientX: mx, clientY: my, ctrlKey: true,
});
const trP = parseTransform(vp1 ? vp1.attrs.transform : '');
report.wheelZoom = {
  scaleBefore: tr1.scale,
  scaleAfter: trW.scale,
  anchorDX: sxAfter - mx,
  anchorDY: syAfter - my,
  pinchScale: trP.scale,
};

byId.get('zoom-fit').dispatch('click', {});
byId.get('zoom-in').dispatch('click', {});
const trIn = parseTransform(vp1 ? vp1.attrs.transform : '');
byId.get('zoom-out').dispatch('click', {});
const trOut = parseTransform(vp1 ? vp1.attrs.transform : '');
byId.get('zoom-reset').dispatch('click', {});
const trReset = parseTransform(vp1 ? vp1.attrs.transform : '');
const resetLabel = byId.get('zoom-reset').textContent;
const resetZoomFar = svg.classList.contains('zoom-far');
byId.get('zoom-fit').dispatch('click', {});
const trFit = parseTransform(vp1 ? vp1.attrs.transform : '');
report.buttons = {
  afterZoomIn: trIn.scale,
  afterZoomOut: trOut.scale,
  afterReset: trReset.scale,
  resetLabel,
  resetZoomFar,
  afterFit: trFit.scale,
};

const firstCard = cards1[0];
const cardStrokeAtFit = svg.style.getPropertyValue('--card-stroke');
const trDragBefore = parseTransform(vp1 ? vp1.attrs.transform : '');
const pdEv = firstCard.dispatch('pointerdown', {
  button: 0, pointerId: 1, clientX: 500, clientY: 400,
});
const mdEv = firstCard.dispatch('mousedown', { button: 0 });
const ssEv = firstCard.dispatch('selectstart', {});
const dsEv = firstCard.dispatch('dragstart', {});
const ctrlDownEv = byId.get('zoom-in').dispatch('pointerdown', {
  button: 0, pointerId: 9, clientX: 10, clientY: 10,
});
const zoomWritesBeforePan = byId.get('zoom-reset')._textWrites;
pane.dispatch('pointermove', { button: 0, pointerId: 1, clientX: 620, clientY: 320 });
const bodyDraggingDuring = body.classList.contains('dragging');
pane.dispatch('pointerup', { button: 0, pointerId: 1, clientX: 620, clientY: 320 });
const zoomWritesAfterPan = byId.get('zoom-reset')._textWrites;
const bodyDraggingAfter = body.classList.contains('dragging');
firstCard.dispatch('click', {});
const trDragAfter = parseTransform(vp1 ? vp1.attrs.transform : '');
const detailHiddenOnDrag = byId.get('detail').hidden;

firstCard.dispatch('pointerdown', { button: 0, pointerId: 2, clientX: 500, clientY: 400 });
firstCard.dispatch('pointerup', { button: 0, pointerId: 2, clientX: 500, clientY: 400 });
firstCard.dispatch('click', {});
byId.get('zoom-reset').dispatch('click', {});
const cardStrokeAtReset = svg.style.getPropertyValue('--card-stroke');
report.dragAndClick = {
  txDelta: trDragAfter.tx - trDragBefore.tx,
  tyDelta: trDragAfter.ty - trDragBefore.ty,
  detailHiddenOnDrag,
  detailHiddenOnTap: byId.get('detail').hidden,
  detailAddress: byId.get('detail-address').textContent,
  pointerDownPrevented: !!pdEv.defaultPrevented,
  mouseDownPrevented: !!mdEv.defaultPrevented,
  selectStartPrevented: !!ssEv.defaultPrevented,
  dragStartPrevented: !!dsEv.defaultPrevented,
  controlDownPrevented: !!ctrlDownEv.defaultPrevented,
  bodyDraggingDuring,
  bodyDraggingAfter,
  zoomLabelWritesOnPan: zoomWritesAfterPan - zoomWritesBeforePan,
  cardStrokeAtFit,
  cardStrokeAtReset,
};

byId.get('zoom-fit').dispatch('click', {});
dispatchWin('keydown', { key: '+' });
const trKeyPlus = parseTransform(vp1 ? vp1.attrs.transform : '');
dispatchWin('keydown', { key: '-' });
const trKeyMinus = parseTransform(vp1 ? vp1.attrs.transform : '');
dispatchWin('keydown', { key: '1' });
const trKeyOne = parseTransform(vp1 ? vp1.attrs.transform : '');
dispatchWin('keydown', { key: '0' });
const trKeyZero = parseTransform(vp1 ? vp1.attrs.transform : '');
dispatchWin('keydown', { key: 'Escape' });
report.keyboard = {
  afterPlus: trKeyPlus.scale,
  afterMinus: trKeyMinus.scale,
  afterOne: trKeyOne.scale,
  afterZero: trKeyZero.scale,
  closedOnEsc: byId.get('detail').hidden,
};

const scaleBeforeResize = parseTransform(vp1 ? vp1.attrs.transform : '').scale;
pane.clientHeight = 500;
if (resizeCb) resizeCb();
const scaleAfterResize = parseTransform(vp1 ? vp1.attrs.transform : '').scale;
pane.clientHeight = 855;
if (resizeCb) resizeCb();
report.resize = {
  scaleBefore: scaleBeforeResize,
  scaleAfter: scaleAfterResize,
};

byId.get('zoom-reset').dispatch('click', {});
const trBeforeReconnect = parseTransform(vp1 ? vp1.attrs.transform : '');
lastES.onmessage({ data: JSON.stringify({
  kind: 'graph', seq: 0, factory: 'cluster', stack: 'stack', steps: clusterSteps,
}) });
const vpAfterReconnect = findViewport(svg);
const trAfterReconnect = parseTransform(vpAfterReconnect ? vpAfterReconnect.attrs.transform : '');
report.reconnect = {
  scaleBefore: trBeforeReconnect.scale,
  scalePreserved: trAfterReconnect.scale,
  txBefore: trBeforeReconnect.tx,
  txPreserved: trAfterReconnect.tx,
};

byId.get('zoom-fit').dispatch('click', {});
lastES.onmessage({ data: JSON.stringify({
  kind: 'graph', seq: 0, factory: 'demo', stack: 'dev', steps: [
    { address: 'resource.vpc', 'node-kind': 'resource', decision: 'create' },
    {
      address: 'resource.subnet',
      'node-kind': 'resource',
      decision: 'create',
      'depends-on': ['resource.vpc'],
    },
  ],
}) });
const vpSmall = findViewport(svg);
const trSmall = parseTransform(vpSmall ? vpSmall.attrs.transform : '');
const cardsSmall = stepCards(svg);
let visSmall = 0;
for (const c of cardsSmall) {
  const { x, y } = cardTranslate(c);
  const sx0 = x * trSmall.scale + trSmall.tx;
  const sy0 = y * trSmall.scale + trSmall.ty;
  const sx1 = (x + 300) * trSmall.scale + trSmall.tx;
  const sy1 = (y + 52) * trSmall.scale + trSmall.ty;
  if (sx0 >= 0 && sx1 <= 1440 && sy0 >= 0 && sy1 <= 855) visSmall++;
}
report.smallFit = {
  scale: trSmall.scale,
  zoomLabel: byId.get('zoom-reset').textContent,
  zoomFar: svg.classList.contains('zoom-far'),
  visibleCount: visSmall,
};

lastES.onmessage({ data: JSON.stringify({
  kind: 'graph', seq: 0, factory: 'demo', stack: 'dev', steps: [],
}) });
report.empty = {
  status: byId.get('status').textContent,
  controlsHidden: controls.hidden,
};

console.log(JSON.stringify(report));
`
