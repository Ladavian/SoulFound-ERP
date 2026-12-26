/* ERP · 扫码模块
 *
 * 用法（写在按钮上即可，不需要额外脚本）：
 *   data-scan-submit="#表单选择器"   识别后把条码填进表单的 code 字段并提交（HTMX 或普通表单）
 *   data-scan-fill="#输入框选择器"   识别后填进输入框（产品档案"扫码录入条码"）
 *
 * 摄像头只在"安全上下文"下可用：https:// 或 localhost。
 * 局域网 http://IP:8123 会被浏览器直接拒绝，这里会给出明确提示并允许手动输入条码。
 */
(function () {
  'use strict';

  var overlay = null;
  var videoEl = null;
  var reader = null;
  var activeTrack = null;
  var generation = 0;
  var preferredKey = 'erp_scan_camera';
  var saving = false;
  var pending = null;

  function isSecure() {
    return window.isSecureContext === true ||
      location.protocol === 'https:' ||
      location.hostname === 'localhost' ||
      location.hostname === '127.0.0.1' ||
      location.hostname === '[::1]';
  }

  function hasCameraApi() {
    return !!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia);
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) node.className = className;
    if (text) node.textContent = text;
    return node;
  }

  function buildOverlay() {
    var root = el('div', 'scan-modal');
    root.setAttribute('role', 'dialog');
    root.setAttribute('aria-label', '扫码');

    var box = el('div', 'scan-modal__box');

    var head = el('div', 'scan-modal__head');
    head.appendChild(el('div', 'scan-modal__title', '扫描条形码'));
    var closeBtn = el('button', 'btn btn--ghost btn--icon', '');
    closeBtn.type = 'button';
    closeBtn.setAttribute('aria-label', '关闭');
    closeBtn.innerHTML = '<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round"><path d="M6 6l12 12M18 6L6 18"/></svg>';
    head.appendChild(closeBtn);
    box.appendChild(head);

    var stage = el('div', 'scan-modal__stage');
    var video = document.createElement('video');
    video.setAttribute('playsinline', '');
    video.setAttribute('muted', '');
    video.muted = true;
    video.className = 'scan-modal__video';
    stage.appendChild(video);
    var frame = el('div', 'scan-modal__frame');
    stage.appendChild(frame);
    box.appendChild(stage);

    var status = el('div', 'scan-modal__status', '正在启动摄像头…');
    box.appendChild(status);

    var manual = el('div', 'scan-modal__manual');
    manual.appendChild(el('div', 'scan-modal__manual-label', '读不出来？直接手动输入条码：'));
    var row = el('div', 'scan-modal__row');
    var input = document.createElement('input');
    input.className = 'input';
    input.type = 'text';
    input.autocapitalize = 'off';
    input.autocomplete = 'off';
    input.placeholder = '输入或粘贴条码';
    var ok = el('button', 'btn btn--primary', '确定');
    ok.type = 'button';
    row.appendChild(input);
    row.appendChild(ok);
    manual.appendChild(row);
    box.appendChild(manual);

    var actions = el('div', 'scan-modal__actions');
    var torch = el('button', 'btn btn--sm', '开闪光灯');
    torch.type = 'button';
    torch.style.display = 'none';
    var cameras = el('select', 'input');
    cameras.setAttribute('aria-label', '选择摄像头');
    cameras.hidden = true;
    cameras.onchange = function () { startCamera(cameras.value, true); };
    var zoom = el('input');
    zoom.type = 'range';
    zoom.hidden = true;
    zoom.setAttribute('aria-label', '镜头变焦');
    actions.appendChild(cameras);
    actions.appendChild(torch);
    actions.appendChild(zoom);
    box.insertBefore(actions, stage);
    status.setAttribute('role', 'status');

    root.appendChild(box);
    document.body.appendChild(root);

    var api = {
      root: root, video: video, status: status, input: input,
      close: closeBtn, ok: ok, torch: torch, cameras: cameras, zoom: zoom,
      frame: frame
    };
    closeBtn.addEventListener('click', function () { close(); });
    root.addEventListener('click', function (e) { if (e.target === root) close(); });
    ok.addEventListener('click', function () { submitText(input.value); });
    input.addEventListener('keydown', function (e) {
      if (e.key === 'Enter') { e.preventDefault(); submitText(input.value); }
    });
    return api;
  }

  function setStatus(text, kind) {
    if (!overlay) return;
    overlay.status.textContent = text;
    overlay.status.className = 'scan-modal__status' + (kind ? ' scan-modal__status--' + kind : '');
  }

  function beep() {
    if (navigator.vibrate) {
      try { navigator.vibrate(60); } catch (err) { /* 忽略 */ }
    }
    if (overlay) {
      overlay.frame.classList.add('scan-modal__frame--hit');
      window.setTimeout(function () {
        if (overlay) overlay.frame.classList.remove('scan-modal__frame--hit');
      }, 220);
    }
  }

  function submitText(raw) {
    var code = (raw || '').trim();
    if (!code) { setStatus('请输入条码内容', 'warn'); return; }
    if (!pending) return;
    if (pending.submitSelector && !document.querySelector(pending.submitSelector)) {
      setStatus('收银台已变化，未提交。请关闭扫码并刷新页面。', 'error');
      return;
    }
    var opts = pending;
    close();
    if (opts.onResult) {
      opts.onResult(code);
      return;
    }
    if (opts.submitSelector) {
      var form = document.querySelector(opts.submitSelector);
      if (!form) return;
      applyToForm(form, code);
      return;
    }
    if (opts.fillSelector) {
      var target = document.querySelector(opts.fillSelector);
      if (!target) return;
      target.value = code;
      target.dispatchEvent(new Event('input', { bubbles: true }));
      target.dispatchEvent(new Event('change', { bubbles: true }));
      target.focus();
    }
  }

  function requestID() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)), function (x) {
      return x.toString(16).padStart(2, '0');
    }).join('');
  }

  // 一次有意扫码只生成一个编号。响应丢失时重发原始参数，不重新扫码。
  async function saveScan(url, data) {
    if (saving) return;
    var panel = document.getElementById('pos-panel');
    var status = document.getElementById('scan-progress');
    if (!status || !panel || !window.htmx || !htmx.swap) {
      alert('收银台组件未就绪，本次未提交，请刷新页面。');
      return;
    }
    saving = true;
    panel.inert = true;
    status.hidden = false;
    status.textContent = '已识别 ' + data.get('code') + '，正在保存…';
    var controller = new AbortController();
    var timeout = setTimeout(function () { controller.abort(); }, 15000);
    try {
      var response = await fetch(url, {
        method: 'POST', body: data, headers: { 'HX-Request': 'true' },
        signal: controller.signal, redirect: 'error'
      });
      if (response.status === 401 || response.status === 403) {
        status.textContent = '登录已失效或没有权限，请重新登录并核对流水。';
        status.scrollIntoView({ block: 'nearest' });
        return;
      }
      if (!response.ok) throw new Error('save');
      var html = await response.text();
      if (!html.includes('data-scan-result')) throw new Error('panel');
      htmx.swap(panel, html, { swapStyle: 'innerHTML', settleDelay: 0 });
      status.hidden = true;
      var notice = panel.querySelector('[data-scan-result]');
      if (notice) notice.scrollIntoView({ block: 'nearest' });
      if (response.headers.get('X-Scan-Record')) beep();
    } catch (err) {
      status.textContent = '未确认条码 ' + data.get('code') + ' 是否入账，请重试原单，勿重新扫码。 ';
      var retry = el('button', 'btn btn--sm', '重试原单');
      retry.type = 'button';
      retry.onclick = function () { saveScan(url, data); };
      status.appendChild(retry);
      status.scrollIntoView({ block: 'nearest' });
    } finally {
      clearTimeout(timeout);
      saving = false;
      panel.inert = false;
    }
  }

  function applyToForm(form, code) {
    form.querySelector('[name="code"]').value = code;
    if (form.id !== 'scan-form') { form.requestSubmit(); return; }
    var data = new URLSearchParams(new FormData(form));
    data.set('request_id', requestID());
    saveScan(form.getAttribute('hx-post'), data);
  }

  document.addEventListener('submit', function (e) {
    if (e.target.id !== 'scan-bind') return;
    e.preventDefault();
    e.stopImmediatePropagation();
    if (!e.submitter || !e.submitter.value) return;
    var data = new URLSearchParams(new FormData(e.target));
    data.set('product_id', e.submitter.value);
    if (!data.get('request_id')) data.set('request_id', requestID());
    saveScan(e.target.getAttribute('hx-post'), data);
  }, true);

  function handleDecoded(result) {
    var text = result && result.getText && result.getText().trim();
    if (text && pending && !overlay.input.value) submitText(text);
  }

  function stopCamera() {
    generation++;
    if (reader) {
      try { reader.reset(); } catch (err) { /* 忽略 */ }
      reader = null;
    }
    if (activeTrack) {
      try { activeTrack.stop(); } catch (err) { /* 忽略 */ }
      activeTrack = null;
    }
    if (videoEl) {
      try { videoEl.srcObject = null; } catch (err) { /* 忽略 */ }
    }
  }

  function close() {
    document.body.classList.remove('scan-open');
    stopCamera();
    if (overlay) {
      overlay.root.remove();
      overlay = null;
    }
    videoEl = null;
    pending = null;
  }

  async function startCamera(deviceId, manual) {
    if (!window.ZXing || !ZXing.BrowserMultiFormatReader) {
      setStatus('扫码组件没有加载成功，请刷新页面重试；也可以手动输入条码。', 'warn');
      return;
    }
    stopCamera();

    var token = generation;
    var ui = overlay;
    var video = ui.video.cloneNode(false);
    video.muted = true;
    video.playsInline = true;
    ui.video.replaceWith(video);
    videoEl = ui.video = video;
    ui.cameras.disabled = true;
    ui.zoom.hidden = true;
    ui.torch.style.display = 'none';
    ui.torch.classList.remove('is-on');
    ui.torch.textContent = '开闪光灯';
    setStatus('正在启动摄像头…');
    var hints = new Map();
    if (ZXing.DecodeHintType && ZXing.BarcodeFormat) {
      hints.set(ZXing.DecodeHintType.POSSIBLE_FORMATS, [
        ZXing.BarcodeFormat.EAN_13, ZXing.BarcodeFormat.EAN_8,
        ZXing.BarcodeFormat.UPC_A, ZXing.BarcodeFormat.UPC_E,
        ZXing.BarcodeFormat.CODE_128, ZXing.BarcodeFormat.CODE_39,
        ZXing.BarcodeFormat.ITF
      ]);
      hints.set(ZXing.DecodeHintType.TRY_HARDER, true);
    }

    try {
      reader = new ZXing.BrowserMultiFormatReader(hints, 350);
    } catch (err) {
      reader = new ZXing.BrowserMultiFormatReader();
    }

    var decoder = reader;
    var constraints = { width: { ideal: 1280 }, height: { ideal: 720 } };
    if (deviceId) constraints.deviceId = { exact: deviceId };
    else constraints.facingMode = { ideal: 'environment' };
    try {
      var stream = await navigator.mediaDevices.getUserMedia({ video: constraints, audio: false });
      if (generation !== token) { stream.getTracks().forEach(function (t) { t.stop(); }); return; }
      var track = activeTrack = stream.getVideoTracks()[0];
      var settings = track.getSettings ? track.getSettings() : {};
      var current = settings.deviceId || deviceId;
      var caps = {};
      try { if (track.getCapabilities) caps = track.getCapabilities() || {}; } catch (err) {}
      async function adjust(options) {
        try { await track.applyConstraints({ advanced: [options] }); }
        catch (err) { if (token === generation) setStatus('当前镜头不支持此调节，可切换摄像头。', 'warn'); }
      }
      if (caps.focusMode && caps.focusMode.includes('continuous')) adjust({ focusMode: 'continuous' });
      if (caps.torch) {
        ui.torch.style.display = '';
        ui.torch.onclick = function () {
          var on = ui.torch.classList.toggle('is-on');
          ui.torch.textContent = on ? '关闪光灯' : '开闪光灯';
          adjust({ torch: on });
        };
      }
      if (caps.zoom && caps.zoom.max > caps.zoom.min) {
        ui.zoom.min = caps.zoom.min;
        ui.zoom.max = Math.min(caps.zoom.max, Math.max(4, caps.zoom.min));
        ui.zoom.step = caps.zoom.step || 0.1;
        ui.zoom.value = settings.zoom || 1;
        ui.zoom.hidden = false;
        ui.zoom.onchange = function () { adjust({ zoom: Number(ui.zoom.value) }); };
      }
      var devices = [];
      try { devices = await navigator.mediaDevices.enumerateDevices(); } catch (err) {}
      if (token !== generation) return;
      devices = devices.filter(function (d) { return d.kind === 'videoinput' && d.deviceId; });
      ui.cameras.replaceChildren(new Option('自动选择后置摄像头', ''));
      devices.forEach(function (d, i) {
        ui.cameras.add(new Option(d.label || '摄像头 ' + (i + 1), d.deviceId));
      });
      ui.cameras.hidden = devices.length < 2;
      ui.cameras.value = current || '';
      ui.cameras.disabled = false;
      track.onended = function () {
        if (token === generation) setStatus('摄像头已暂停，请切换镜头或重新打开扫码。', 'warn');
      };
      await decoder.decodeFromStream(stream, video, function (result) {
        if (generation === token && result) handleDecoded(result);
      });
      if (generation !== token) { decoder.reset(); return; }
      if (manual) {
        try { localStorage.setItem(preferredKey, deviceId || ''); } catch (err) {}
      }
      setStatus('对准商品条形码，保持清晰。模糊时可切换镜头或稍微拉远。', 'live');
    } catch (err) {
      if (generation !== token) return;
      stopCamera();
      ui.cameras.disabled = false;
      if (err.name === 'NotAllowedError' || err.name === 'SecurityError') {
        setStatus('请允许摄像头权限，或手动输入条码。', 'error');
      } else if (deviceId) {
        try { localStorage.removeItem(preferredKey); } catch (ignore) {}
        return startCamera('', false);
      } else {
        setStatus('摄像头无法启动，请关闭其他相机应用后重试，或手动输入条码。', 'error');
      }
    }
  }

  function open(opts) {
    if (overlay) close();
    pending = opts || {};
    overlay = buildOverlay();
    document.body.classList.add('scan-open');

    if (!hasCameraApi()) {
      setStatus('这个浏览器不支持调用摄像头。请手动输入条码，或换用 Chrome / Safari。', 'error');
      overlay.input.focus();
      return;
    }
    if (!isSecure()) {
      setStatus('浏览器只允许在 HTTPS 下调用摄像头（当前是 http://' + location.host + '）。请在反向代理上配置证书后重试，或手动输入条码。', 'error');
      overlay.input.focus();
      return;
    }
    var saved = '';
    try { saved = localStorage.getItem(preferredKey); } catch (err) {}
    startCamera(saved, false);
  }

  document.addEventListener('click', function (e) {
    var btn = e.target.closest('[data-scan-submit],[data-scan-fill],[data-scan-lookup]');
    if (!btn) return;
    e.preventDefault();
    if (saving) return;
    var progress = document.getElementById('scan-progress');
    if (progress && !progress.hidden && !confirm('上一笔尚未确认。请先核对最近流水。确定要开始新的一笔吗？')) return;
    var opts = {
      submitSelector: btn.getAttribute('data-scan-submit'),
      fillSelector: btn.getAttribute('data-scan-fill')
    };
    open(opts);
  });

  document.addEventListener('keydown', function (e) {
    if (e.key === 'Escape' && overlay) close();
  });

  window.addEventListener('pagehide', close);
  document.addEventListener('visibilitychange', function () {
    if (document.hidden && overlay) close();
  });

  window.ERPScan = { open: open, close: close, isSecure: isSecure, hasCameraApi: hasCameraApi };
})();
