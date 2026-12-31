/* BoLog · 应用内音效（Web Audio 合成，不依赖音频文件）
 * 打卡 / 记录保存 / 记账时播一下短提示音；设置页可开关（localStorage：bol_sfx = '1'|'0'，默认开）。
 * 浏览器/WebView 需要用户先与页面交互后才允许出声：在首次 touchstart/pointerdown/keydown 时解锁 AudioContext；
 * 未解锁或设备静音时静默降级，不影响其它功能。 */
(function () {
  'use strict';
  var LS_KEY = 'bol_sfx';
  var enabled = true;
  try { enabled = localStorage.getItem(LS_KEY) !== '0'; } catch (e) {}
  var ctx = null, master = null;

  function ensureCtx() {
    if (ctx) return ctx;
    var AC = window.AudioContext || window.webkitAudioContext;
    if (!AC) return null;
    try {
      ctx = new AC();
      master = ctx.createGain();
      master.gain.value = 0.45;
      master.connect(ctx.destination);
    } catch (e) { ctx = null; }
    return ctx;
  }
  function unlock() {
    var c = ensureCtx();
    if (c && c.state === 'suspended') { try { c.resume(); } catch (e) {} }
  }
  function tone(freq, delay, dur, type, vol) {
    if (!ctx || !master) return;
    var t0 = ctx.currentTime + (delay || 0);
    var o = ctx.createOscillator();
    var g = ctx.createGain();
    o.type = type || 'sine';
    o.frequency.setValueAtTime(freq, t0);
    g.gain.setValueAtTime(0.0001, t0);
    g.gain.exponentialRampToValueAtTime(vol || 0.2, t0 + 0.012);
    g.gain.exponentialRampToValueAtTime(0.0001, t0 + (dur || 0.15));
    o.connect(g);
    g.connect(master);
    o.start(t0);
    o.stop(t0 + (dur || 0.15) + 0.03);
  }
  var SOUNDS = {
    check: function () { tone(880, 0, 0.14, 'sine', 0.24); tone(1318.5, 0.06, 0.2, 'sine', 0.2); },
    uncheck: function () { tone(659.3, 0, 0.1, 'sine', 0.16); tone(493.9, 0.06, 0.14, 'sine', 0.13); },
    save: function () { tone(784, 0, 0.1, 'sine', 0.2); tone(1046.5, 0.055, 0.16, 'sine', 0.2); },
    bill: function () { tone(987.8, 0, 0.08, 'triangle', 0.16); tone(1318.5, 0.055, 0.1, 'triangle', 0.16); tone(1568, 0.11, 0.18, 'sine', 0.16); },
    remind: function () { tone(784, 0, 0.14, 'sine', 0.22); tone(987.8, 0.12, 0.14, 'sine', 0.2); tone(1174.7, 0.24, 0.22, 'sine', 0.18); }
  };
  function play(name) {
    if (!enabled) return;
    try {
      var c = ensureCtx();
      if (!c) return;
      var fn = SOUNDS[name] || SOUNDS.save;
      if (c.state === 'running') { fn(); return; }
      // iOS 首次出声前 AudioContext 是 suspended，resume() 是异步的：等它真正 running 再播，避免第一次点击无声
      var p = c.resume();
      if (p && p.then) {
        p.then(function () { if (ctx && ctx.state === 'running') fn(); }).catch(function () {});
      }
    } catch (e) {}
  }
  function setEnabled(v) {
    enabled = !!v;
    try { localStorage.setItem(LS_KEY, enabled ? '1' : '0'); } catch (e) {}
    refresh();
  }
  function refresh() {
    var seg = document.getElementById('sfx-seg');
    if (!seg) return;
    var btns = seg.querySelectorAll('[data-sfx]');
    for (var i = 0; i < btns.length; i++) {
      btns[i].classList.toggle('active', btns[i].getAttribute('data-sfx') === (enabled ? '1' : '0'));
    }
  }
  document.addEventListener('click', function (e) {
    var target = e.target;
    if (!target || !target.closest) return;
    if (target.closest('[data-sfx-test]')) {
      // 试听：若当前是关闭状态则顺带打开，再播一遍，方便在设置页直接确认有没有声音
      if (!enabled) setEnabled(true);
      play('check');
      return;
    }
    var el = target.closest('[data-sfx]');
    if (!el) return;
    var want = el.getAttribute('data-sfx') === '1';
    setEnabled(want);
    if (want) play('check');
  });
  ['touchstart', 'pointerdown', 'keydown'].forEach(function (t) {
    document.addEventListener(t, unlock, { capture: true, passive: true });
  });
  window.BoSfx = { play: play, unlock: unlock, isEnabled: function () { return enabled; }, setEnabled: setEnabled };
  window.__bologSfxRefresh = refresh;
})();
