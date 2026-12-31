/* BoLog v2.0 账号与同步的纯逻辑（不碰 DOM，可在 Node 里单测）
 * - 注册 / 登录 / 修改资料时的字段校验（与服务端规则保持一致）
 * - 同步状态 → 左下角与个人信息页的文案 / 状态点
 * - 头像占位（用户名首字 + 配色）等小工具
 */
(function(root, factory){
  if(typeof module === 'object' && module.exports){ module.exports = factory(); }
  else { root.BoAccount = factory(); }
})(typeof self !== 'undefined' ? self : this, function(){
  'use strict';

  const EMAIL_RE = /^[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}$/i;
  const USERNAME_RE = /^[A-Za-z0-9_]{3,20}$/;

  function normEmail(s){ return String(s == null ? '' : s).trim().toLowerCase(); }

  function usernameError(s){
    s = String(s == null ? '' : s).trim();
    if(!s) return '请填写用户名';
    if(s.length < 3 || s.length > 20) return '用户名需为 3–20 位字母、数字或下划线';
    if(!USERNAME_RE.test(s)) return '用户名只能包含字母、数字和下划线';
    if(!/[A-Za-z]/.test(s)) return '用户名需包含至少一个字母，不能全是数字';
    return '';
  }

  function emailError(s){
    s = String(s == null ? '' : s).trim();
    if(!s) return '请填写邮箱';
    if(s.length > 254 || !EMAIL_RE.test(s)) return '邮箱格式不正确';
    return '';
  }

  function passwordError(s){
    s = String(s == null ? '' : s);
    if(!s) return '请填写密码';
    if(s.length < 8) return '密码至少 8 位';
    if(s.length > 128) return '密码过长（最多 128 个字符）';
    if(!/[A-Za-z]/.test(s) || !/[0-9]/.test(s)) return '密码需同时包含字母和数字';
    return '';
  }

  function codeError(s){
    s = String(s == null ? '' : s).replace(/\D/g, '');
    if(!s) return '请输入 6 位验证码';
    if(s.length !== 6) return '请输入 6 位数字验证码';
    return '';
  }

  function pad(n){ return String(n).padStart(2, '0'); }

  /** 同步时间：今天 HH:mm / 昨天 HH:mm / M月D日 HH:mm */
  function fmtSyncTime(ms, nowMs){
    if(!ms) return '';
    const d = new Date(ms);
    if(isNaN(d.getTime())) return '';
    const now = new Date(nowMs == null ? Date.now() : nowMs);
    const hm = pad(d.getHours()) + ':' + pad(d.getMinutes());
    const sameDay = d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate();
    if(sameDay) return hm;
    const y = new Date(now.getTime() - 86400000);
    if(d.getFullYear() === y.getFullYear() && d.getMonth() === y.getMonth() && d.getDate() === y.getDate()) return '昨天 ' + hm;
    return (d.getMonth() + 1) + '月' + d.getDate() + '日 ' + hm;
  }

  /**
   * 同步状态 → 展示文案。
   * 返回 { key, dot, text, sub }：dot 为 ok / warn / none
   */
  function syncBadge(st, nowMs){
    st = st || {};
    if(!st.loggedIn){
      return { key:'guest', dot:'none', text:'未登录', sub:'数据仅保存在本机' };
    }
    if(st.needLogin || st.status === 'needLogin'){
      return { key:'relogin', dot:'warn', text:'登录已过期', sub:'点此重新登录，本机数据不变' };
    }
    if(st.status === 'conflict'){
      return { key:'conflict', dot:'warn', text:'需要处理同步冲突', sub:'点击选择保留哪一份数据' };
    }
    if(st.status === 'syncing' || st.status === 'pending'){
      return { key:'syncing', dot:'warn', text:'同步中…', sub: st.dirty ? '本机改动正在同步到云端' : '正在与云端同步' };
    }
    if(st.status === 'offline'){
      return {
        key: 'offline', dot:'warn',
        text: st.dirty ? '离线 · 待同步' : '离线',
        sub: st.dirty ? '联网后会自动补传，数据已保存在本机' : '联网后会自动同步'
      };
    }
    if(st.status === 'error'){
      return { key:'error', dot:'warn', text:'同步失败', sub:'稍后会自动重试' };
    }
    return { key:'synced', dot:'ok', text:'已同步', sub: fmtSyncTime(st.lastSyncAt, nowMs) ? '上次同步 ' + fmtSyncTime(st.lastSyncAt, nowMs) : '已与云端同步' };
  }

  function initials(name){
    const s = String(name == null ? '' : name).trim();
    if(!s) return '?';
    return s.slice(0, 1).toUpperCase();
  }

  /** 用户名 → 头像占位配色序号 0–5（同名稳定） */
  function avatarTone(name){
    const s = String(name == null ? '' : name);
    let h = 0;
    for(let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) % 997;
    return h % 6;
  }

  return {
    normEmail, usernameError, emailError, passwordError, codeError,
    fmtSyncTime, syncBadge, initials, avatarTone
  };
});
