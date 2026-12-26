// node --test scripts/scan.test.cjs
const { test } = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const source = fs.readFileSync(__dirname + '/../internal/assets/static/js/scan.js', 'utf8');

test('切换三颗后置镜头，忽略旧回调，重试沿用原单号，同款再次扫码独立记账', async () => {
  const nodes = [], decoders = [], requests = [], cameras = [], tracks = [];
  const events = {};
  const tick = () => new Promise(resolve => setImmediate(resolve));
  class Element {
    constructor(tag) {
      this.tag = tag;
      this.style = {};
      this.classList = {add(){}, remove(){}};
      this.value = '';
      nodes.push(this);
    }
    addEventListener() {}
    appendChild(child) { this.last = child; }
    insertBefore() {}
    remove() {}
    scrollIntoView() {}
    replaceWith() {}
    replaceChildren() {}
    cloneNode() { return new Element(this.tag); }
    querySelector() { return this; }
    getAttribute() { return '/markets/1/scan'; }
    setAttribute() {}
    add() {}
  }
  const form = new Element('form'), panel = new Element('div'), status = new Element('div');
  form.id = 'scan-form';
  const storage = new Map();
  class Reader {
    reset() {}
    async decodeFromStream(stream, video, callback) { decoders.push(callback); }
  }
  const mediaDevices = {
    async enumerateDevices() {
      return ['front','wide','ultra','tele'].map(deviceId => ({kind:'videoinput', deviceId, label:deviceId}));
    },
    async getUserMedia({video}) {
      const deviceId = video.deviceId?.exact || 'wide';
      cameras.push(deviceId);
      if (deviceId === 'missing') throw new Error('missing');
      const track = {stop(){this.stopped = true;}, getSettings:()=>({deviceId})};
      tracks.push(track);
      return {getVideoTracks:()=>[track],getTracks:()=>[track]};
    }
  };
  const context = {
    navigator: {mediaDevices}, isSecureContext:true, crypto, setTimeout, clearTimeout, AbortController,
    URLSearchParams, Option:class {}, FormData:class { constructor(f){return [['code', f.value],['payment','cash']];} },
    localStorage: {getItem:k=>storage.get(k),setItem:(k,v)=>storage.set(k,v),removeItem:k=>storage.delete(k)},
    addEventListener(){}, ZXing:{BrowserMultiFormatReader:Reader},
    document:{ body:new Element('body'), addEventListener(k,fn){events[k]=fn;}, createElement:t=>new Element(t),
      querySelector:()=>form, getElementById:id=>id==='pos-panel'?panel:status },
    htmx:{swap(target,html,options){assert.equal(target,panel);assert.equal(options.swapStyle,'innerHTML');}},
    async fetch(url, opts) {
      requests.push(opts.body.toString());
      if (requests.length === 1) throw new Error('lost response');
      return {ok:true, text:async()=>'data-scan-result',headers:{get:()=> '1'}};
    }
  };
  context.window = context;
  vm.runInNewContext(source,context);
  async function open(){context.ERPScan.open({submitSelector:'#scan-form'});await tick();}
  await open();
  const select = nodes.find(n=>n.tag==='select');
  assert.equal(select.value,'wide');
  for (const id of ['ultra','tele']) {
    select.value=id; select.onchange(); await tick();
  }
  assert.deepEqual(cameras,['wide','ultra','tele']);
  const code = {getText:()=> '036000291452'};
  decoders[0](code);
  assert.equal(requests.length,0);
  decoders[2](code);decoders[2](code);await tick();
  assert.equal(requests.length,1);
  assert.ok(tracks.every(t=>t.stopped));
  assert.match(status.textContent,/未确认/);
  status.last.onclick(); await tick();
  assert.equal(requests[0],requests[1]);
  assert.ok(status.hidden);
  await open();
  assert.equal(cameras.at(-1),'tele');
  decoders.at(-1)(code);await tick();
  assert.equal(requests.length,3);
  assert.notEqual(requests[1],requests[2]);
  storage.set('erp_scan_camera','missing');
  await open();
  assert.deepEqual(cameras.slice(-2),['missing','wide']);
  context.document.hidden=true;
  events.visibilitychange();
  assert.ok(tracks.at(-1).stopped);
});
