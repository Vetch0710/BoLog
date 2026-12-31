/* BoLog 手机网页版 · 禁止页面缩放（双指捏合 / 触控板捏合）
 * 网页默认可以缩放；放大后视觉视口 ≠ 布局视口，会出现顶部栏被裁、卡片贴边等“错位”。
 * 三层兜底：
 *   1) viewport meta: maximum-scale=1, user-scalable=no
 *   2) CSS: html { touch-action: pan-x pan-y }（mobile.css）
 *   3) 本脚本：拦截 iOS 的 gesture 事件与多指 touchmove（iOS 10+ 会忽略 user-scalable=no）
 * 注意：不拦截双击/单击，避免误伤快速连续点击；双击缩放由 1) 和 2) 控制。 */
(function () {
  function stop(e) {
    if (e.cancelable !== false) e.preventDefault();
  }
  ['gesturestart', 'gesturechange', 'gestureend'].forEach(function (t) {
    document.addEventListener(t, stop, { passive: false });
  });
  document.addEventListener('touchmove', function (e) {
    if (e.touches && e.touches.length > 1) stop(e);
  }, { passive: false });
  document.addEventListener('wheel', function (e) {
    if (e.ctrlKey) stop(e); // 桌面/触控板捏合缩放兜底
  }, { passive: false });
})();
