/* ERP · 前端交互
   - PWA 安装引导与服务注册
   - 在线/离线状态提示
   - 市集录入的断网自动重试（市集现场信号差时最实用）
   - 局部刷新后恢复输入焦点
*/
(function () {
  'use strict';

  /* ---------------------------------------------------------------- PWA */
  var installBar = document.getElementById('install-bar');
  var installBtn = document.getElementById('install-btn');
  var installDismiss = document.getElementById('install-dismiss');
  var deferredPrompt = null;
  var DISMISS_KEY = 'erp_install_dismissed_at';

  function dismissedRecently() {
    try {
      var at = parseInt(localStorage.getItem(DISMISS_KEY) || '0', 10);
      return at && Date.now() - at < 1000 * 60 * 60 * 24 * 14;
    } catch (e) {
      return false;
    }
  }

  function isMobile() {
    // 与样式断点保持一致：PC 端不打扰，只在手机上提示装到桌面
    return window.matchMedia('(max-width: 900px)').matches;
  }

  function showInstallBar() {
    if (!installBar || dismissedRecently()) return;
    if (!isMobile()) return;
    // 已经是独立窗口（已安装）就不再提示
    var standalone = window.matchMedia('(display-mode: standalone)').matches ||
      window.navigator.standalone === true;
    if (standalone) return;
    installBar.classList.add('is-visible');
  }

  window.addEventListener('beforeinstallprompt', function (e) {
    // PC 端（Chrome 桌面）也会触发这个事件，但那里不需要引导，直接忽略
    if (!isMobile()) return;
    e.preventDefault();
    deferredPrompt = e;
    showInstallBar();
  });

  if (installBtn) {
    installBtn.addEventListener('click', function () {
      if (!deferredPrompt) {
        alert('请用浏览器菜单里的「添加到主屏幕」来完成安装。\niOS Safari：点底部分享按钮 → 添加到主屏幕。');
        return;
      }
      deferredPrompt.prompt();
      deferredPrompt.userChoice.then(function () {
        deferredPrompt = null;
        if (installBar) installBar.classList.remove('is-visible');
      });
    });
  }
  if (installDismiss) {
    installDismiss.addEventListener('click', function () {
      if (installBar) installBar.classList.remove('is-visible');
      try { localStorage.setItem(DISMISS_KEY, String(Date.now())); } catch (e) {}
    });
  }

  window.addEventListener('appinstalled', function () {
    if (installBar) installBar.classList.remove('is-visible');
  });

  if ('serviceWorker' in navigator) {
    window.addEventListener('load', function () {
      // 清理历史遗留：早期版本把 Service Worker 注册在 /static/sw.js，
      // 那种注册的作用域最多覆盖 /static/，会长期把旧的 css/js 喂给页面
      // （表现为改了样式但手机上没变化、按钮点不动）。这里主动注销它。
      navigator.serviceWorker.getRegistrations().then(function (regs) {
        regs.forEach(function (reg) {
          var worker = reg.active || reg.installing || reg.waiting;
          var script = worker && worker.scriptURL ? worker.scriptURL : '';
          if (script.indexOf('/static/sw.js') !== -1) {
            reg.unregister().catch(function () {});
          }
        });
      }).catch(function () {});

      navigator.serviceWorker.register('/sw.js', { scope: '/' }).catch(function () {});
    });
  }

  /* ------------------------------------------------------------ 在线状态 */
  var offlineBanner = document.getElementById('offline-banner');
  function syncOnline() {
    if (!offlineBanner) return;
    if (navigator.onLine) {
      offlineBanner.classList.remove('is-visible');
    } else {
      offlineBanner.classList.add('is-visible');
    }
  }
  window.addEventListener('online', syncOnline);
  window.addEventListener('offline', syncOnline);
  syncOnline();

  /* --------------------------------------------------- 保存状态与失败重试 */
  var MAX_RETRY = 5;

  function setState(elt, state, text) {
    if (!elt) return;
    var row = elt.closest('.entry-row') || elt;
    var badge = row.querySelector('.save-state');
    row.classList.remove('is-saving', 'is-saved', 'is-error');
    if (state === 'saving') row.classList.add('is-saving');
    if (state === 'saved') row.classList.add('is-saved');
    if (state === 'error') row.classList.add('is-error');
    if (badge && text) badge.textContent = text;
  }

  function isRetryable(elt) {
    if (!elt) return false;
    if (elt.dataset && elt.dataset.retryable === '1') return true;
    var row = elt.closest && elt.closest('[data-retryable="1"]');
    return !!row;
  }

  function scheduleRetry(elt) {
    var target = isRetryable(elt) ? (elt.closest('[data-retryable="1"]') || elt) : null;
    if (!target) return;
    var n = parseInt(target.dataset.retryCount || '0', 10);
    if (n >= MAX_RETRY) {
      setState(target, 'error', '保存失败，请检查网络后重新输入');
      return;
    }
    target.dataset.retryCount = String(n + 1);
    var delay = Math.min(1000 * Math.pow(2, n), 15000);
    setState(target, 'saving', '网络中断，' + Math.round(delay / 1000) + ' 秒后自动重试…');
    window.setTimeout(function () {
      if (!target.isConnected || target.dataset.retryCount !== String(n + 1)) return;
      if (!navigator.onLine) {
        scheduleRetry(target);
        return;
      }
      if (window.htmx) window.htmx.trigger(target, 'change');
    }, delay);
  }

  document.addEventListener('htmx:sendError', function (e) {
    scheduleRetry(e.detail && e.detail.elt);
  });

  document.addEventListener('htmx:responseError', function (e) {
    var elt = e.detail && e.detail.elt;
    var status = e.detail && e.detail.xhr && e.detail.xhr.status;
    if (isRetryable(elt) && status >= 500) {
      scheduleRetry(elt);
      return;
    }
    if (e.detail && e.detail.xhr && e.detail.xhr.status === 403) {
      alert('当前账号没有执行该操作的权限。');
      return;
    }
    // 其他错误：提示刷新
    var row = elt && elt.closest ? elt.closest('.entry-row') : null;
    if (row) setState(row, 'error', '操作失败，请刷新页面重试');
  });

  document.addEventListener('htmx:afterRequest', function (e) {
    var elt = e.detail && e.detail.elt;
    var target = elt && elt.closest ? (elt.closest('[data-retryable="1"]') || elt) : null;
    if (target && e.detail.successful) {
      target.dataset.retryCount = '0';
      setState(target, 'saved');
      window.setTimeout(function () { setState(target, 'idle'); }, 1600);
    }
  });

  /* --------------------------------------------------- 刷新后恢复输入焦点 */
  var lastFocus = null;

  document.addEventListener('htmx:beforeRequest', function () {
    var a = document.activeElement;
    if (a && a.name) {
      var row = a.closest('[data-item-id]');
      lastFocus = { name: a.name, itemId: row ? row.dataset.itemId : null };
    }
  });

  document.addEventListener('htmx:afterSwap', function () {
    if (!lastFocus) return;
    var sel = lastFocus.itemId
      ? '[data-item-id="' + lastFocus.itemId + '"] [name="' + lastFocus.name + '"]'
      : '[name="' + lastFocus.name + '"]';
    var el = document.querySelector(sel);
    lastFocus = null;
    if (!el) return;
    el.focus();
    if (el.setSelectionRange && (el.type === 'text' || el.type === 'search')) {
      try { el.setSelectionRange(el.value.length, el.value.length); } catch (e) {}
    }
  });

  /* ------------------------------------------------------ 提示消息自动消失 */
  window.setTimeout(function () {
    document.querySelectorAll('.flash-stack .alert--success').forEach(function (el) {
      el.style.transition = 'opacity .4s';
      el.style.opacity = '0';
      window.setTimeout(function () { el.remove(); }, 420);
    });
  }, 5000);

  /* ------------------------------------------- 表单重复提交与按钮加载状态 */
  document.addEventListener('submit', function (e) {
    var form = e.target;
    // HTMX 自行管理请求生命周期。禁用提交按钮会丢失按钮的 name/value。
    if (e.defaultPrevented || !form || form.hasAttribute('hx-post') || form.method !== 'post') return;
    if (form.dataset.submitted === '1') {
      if (form && form.dataset.submitted === '1') e.preventDefault();
      return;
    }
    form.dataset.submitted = '1';
    var btn = e.submitter || form.querySelector('button[type="submit"]');
    if (!btn || btn.name) window.setTimeout(function () { delete form.dataset.submitted; }, 6000);
    if (btn && !btn.name) {
      btn.disabled = true;
      var original = btn.innerHTML;
      btn.innerHTML = '<span>处理中…</span>';
      window.setTimeout(function () {
        form.dataset.submitted = '0';
        btn.disabled = false;
        btn.innerHTML = original;
      }, 6000);
    }
  });

  /* ------------------------------------------------- 数字输入整页回车提交 */
  document.addEventListener('keydown', function (e) {
    if (e.key !== 'Enter') return;
    var el = e.target;
    if (!el || el.tagName !== 'INPUT') return;
    // 市集录入行内回车：立刻触发本行保存
    var row = el.closest('[data-retryable="1"]');
    if (row && window.htmx) {
      e.preventDefault();
      el.blur();
      window.htmx.trigger(row, 'change');
    }
  });

  /* ------------------------------------------------- 用户权限勾选（用户管理页）
     role 只是预设模板：切换角色按角色默认值重新勾选，
     用户也可以逐项增减，最终以勾选结果为准。 */
  window.permEditor = function (opts) {
    var defaults = opts.defaults || {};
    return {
      role: opts.role,
      perms: (opts.current && opts.current.length ? opts.current : (defaults[opts.role] || [])).slice(),
      init: function () {
        var self = this;
        this.$watch('role', function () { self.applyRole(); });
      },
      allKeys: function () {
        return Array.prototype.map.call(
          document.querySelectorAll('input[name="permissions"][type="checkbox"]'),
          function (el) { return el.value; }
        );
      },
      checkedCount: function () { return this.perms.length; },
      selectAll: function () { this.perms = this.allKeys(); },
      clearAll: function () { this.perms = []; },
      applyRole: function () { this.perms = (defaults[this.role] || []).slice(); },
      toggleGroup: function () {
        var keys = Array.prototype.slice.call(arguments);
        var self = this;
        var allOn = keys.every(function (k) { return self.perms.indexOf(k) !== -1; });
        if (allOn) {
          this.perms = this.perms.filter(function (p) { return keys.indexOf(p) === -1; });
        } else {
          keys.forEach(function (k) {
            if (self.perms.indexOf(k) === -1) self.perms.push(k);
          });
        }
      }
    };
  };


  /* ------------------------------------------------- 收银台产品筛选
     搜索框在 HTMX 刷新的面板之外，所以输入内容不会被冲掉；
     产品块用 data-search 携带可搜索文本，避免把文本拼进 JS 表达式。 */
  window.posFilter = function () {
    return {
      q: '',
      visible: 0,
      init: function () {
        this.count();
      },
      match: function (haystack) {
        var q = (this.q || '').trim().toLowerCase();
        if (!q) return true;
        return String(haystack || '').toLowerCase().indexOf(q) !== -1;
      },
      count: function () {
        var self = this;
        var n = 0;
        var list = document.querySelectorAll('#pos-panel .pos-tile');
        Array.prototype.forEach.call(list, function (el) {
          if (self.match(el.getAttribute('data-search'))) n++;
        });
        this.visible = n;
      }
    };
  };

  /* HTMX 换入的新节点交给 Alpine 重新初始化，
     保证局部刷新后 x-show / x-text 依然生效。 */
  document.body.addEventListener('htmx:afterSwap', function (e) {
    if (window.Alpine && e.detail && e.detail.target) {
      window.Alpine.initTree(e.detail.target);
    }
    var panel = document.getElementById('pos-panel');
    var scope = panel && panel.closest('[x-data]');
    if (scope && window.Alpine && typeof window.Alpine.$data === 'function') {
      try { window.Alpine.$data(scope).count(); } catch (err) { /* 忽略 */ }
    }
  });


  /* ------------------------------------------------- 侧边栏滚动位置
     菜单项多的时候要滚动才能看到下面几项；点完会整页刷新，
     滚动条回到顶部，用户就又得重新往下拉。这里把位置记在 sessionStorage。 */
  (function restoreNavScroll() {
    var nav = document.querySelector('.sidebar__nav');
    if (!nav) return;
    var KEY = 'erp_nav_scroll';
    var saved = 0;
    try { saved = parseInt(sessionStorage.getItem(KEY) || '0', 10) || 0; } catch (e) { saved = 0; }

    function apply() {
      if (saved > 0) {
        nav.scrollTop = saved;
        // 保存的位置可能超出当前可滚动范围（例如换到菜单更少的页面）
        if (nav.scrollTop > 0) return;
      }
      // 没有记录时，至少保证当前选中的那一项可见
      var active = nav.querySelector('.nav-item.is-active');
      if (!active) return;
      var top = active.offsetTop;
      var bottom = top + active.offsetHeight;
      if (top < nav.scrollTop || bottom > nav.scrollTop + nav.clientHeight) {
        nav.scrollTop = Math.max(0, top - nav.clientHeight / 2 + active.offsetHeight / 2);
      }
    }

    apply();
    // 字体与图标加载完布局可能还会变，再补一次
    window.requestAnimationFrame(apply);
    window.addEventListener('load', apply);

    nav.addEventListener('scroll', function () {
      try { sessionStorage.setItem(KEY, String(nav.scrollTop)); } catch (e) { /* 忽略 */ }
    }, { passive: true });
  })();


  /* ------------------------------------------------- 产品图悬停放大
     表格外层是 overflow:auto，直接放大的图会被裁掉，
     所以用固定定位的浮层，跟着缩略图的位置走。 */
  (function imageZoom() {
    if (window.matchMedia && window.matchMedia('(hover: none)').matches) return;
    var box = null;

    function ensure() {
      if (!box) {
        box = document.createElement('img');
        box.id = 'img-zoom';
        box.alt = '';
        document.body.appendChild(box);
      }
      return box;
    }

    function place(thumb) {
      var el = ensure();
      el.src = thumb.getAttribute('data-zoom');
      var r = thumb.getBoundingClientRect();
      var size = el.offsetWidth || 240;
      var left = r.right + 12;
      // 右边放不下就放左边
      if (left + size > window.innerWidth - 8) left = Math.max(8, r.left - size - 12);
      var top = r.top + r.height / 2 - size / 2;
      top = Math.max(8, Math.min(top, window.innerHeight - size - 8));
      el.style.left = left + 'px';
      el.style.top = top + 'px';
      el.classList.add('is-on');
    }

    function hide() {
      if (box) box.classList.remove('is-on');
    }

    document.addEventListener('mouseover', function (e) {
      var el = e.target.closest ? e.target.closest('[data-zoom]') : null;
      if (el) place(el);
    });
    document.addEventListener('mouseout', function (e) {
      var el = e.target.closest ? e.target.closest('[data-zoom]') : null;
      if (el) hide();
    });
    window.addEventListener('scroll', hide, { passive: true });
  })();

})();

// 费用编辑器通过事件委托支持 HTMX 替换后的面板。每项费用独立命名，移除中间行不会串位。
(function () {
  let nextKey = 0;
  function addRate(form, row) {
    const change = form.querySelector('[data-new-rate]').content.firstElementChild.cloneNode(true);
    const key = row.querySelector('[name=fee_key]').value;
    change.querySelectorAll('input').forEach(input => { input.name = input.name.replace(/_new$/, '_' + key); });
    const existing = row.querySelectorAll('[type="datetime-local"]');
    const input = change.querySelector('[type="datetime-local"]');
    input.min = form.dataset.start + 'T00:00';
    input.max = form.dataset.end + 'T23:59';
    const day = existing.length ? existing[existing.length - 1].value.slice(0,10) : form.dataset.start;
    if (day && day < form.dataset.end) {
      const next = new Date(day + 'T00:00:00Z');
      next.setUTCDate(next.getUTCDate() + 1);
      input.value = next.toISOString().slice(0,16);
    }
    row.querySelector('[data-rates]').appendChild(change);
  }
  document.addEventListener('change', e => {
    if (!e.target.matches('[data-fees] select[name=calc]')) return;
    const row = e.target.closest('[data-fee-row]');
    row.dataset.mode = e.target.value;
    if (e.target.value === 'timed' && !row.querySelector('.fee-change')) addRate(e.target.form, row);
  });
  document.addEventListener('click', e => {
    const btn = e.target.closest('[data-fees] button[type=button]');
    if (!btn) return;
    const form = btn.form;
    const row = btn.closest('[data-fee-row]');
    if (btn.hasAttribute('data-add-fee')) {
      const item = form.querySelector('[data-new-expense]').content.firstElementChild.cloneNode(true);
      item.querySelector('[name=fee_key]').value = 'new' + (++nextKey);
      form.querySelector('[data-expenses]').appendChild(item);
      item.querySelector('select').focus();
    } else if (btn.hasAttribute('data-add-rate')) addRate(form, row);
    else if (btn.hasAttribute('data-remove-rate')) btn.closest('.fee-change').remove();
    else if (btn.hasAttribute('data-remove-fee') && confirm('移除这项费用？保存费用后生效。')) row.remove();
  });
})();
