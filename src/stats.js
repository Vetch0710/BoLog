/*
 * BoLog 统计口径（纯函数，不碰 DOM 与存储）
 * 浏览器里挂到 window.BoStats；Node 里 require() 直接用于单测。
 */
(function (root, factory) {
  if (typeof module === 'object' && module.exports) module.exports = factory();
  else root.BoStats = factory();
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
  'use strict';

  function pad2(n) {
    return String(n).padStart(2, '0');
  }

  /** 把 YYYY-MM-DD 当成 UTC 零点，得到可用于加减的毫秒数（只用来算日期差） */
  function dayMs(s) {
    const a = s.split('-').map(Number);
    return Date.UTC(a[0], a[1] - 1, a[2]);
  }

  function addDays(s, n) {
    const a = s.split('-').map(Number);
    const d = new Date(Date.UTC(a[0], a[1] - 1, a[2] + n));
    return `${d.getUTCFullYear()}-${pad2(d.getUTCMonth() + 1)}-${pad2(d.getUTCDate())}`;
  }

  function round2(n) {
    return Math.round(n * 100) / 100;
  }

  /**
   * 打卡统计
   * @param {Array} logs 该事项的全部打卡记录
   * @param {string} today 本地今天 YYYY-MM-DD
   * @param {string} start 区间起（含）
   * @param {string} end 区间止（含）
   */
  function checkStats(logs, today, start, end) {
    const dateSet = new Set(logs.map((l) => l.date));
    const dates = [...dateSet].sort();
    const inRange = dates.filter((d) => d >= start && d <= end);

    // 当前连续：今天已打卡则从今天往前数；今天还没打卡则从昨天开始数（今天尚未结束，不算断）
    let current = 0;
    let cursor = dateSet.has(today) ? today : addDays(today, -1);
    while (dateSet.has(cursor)) {
      current++;
      cursor = addDays(cursor, -1);
    }

    // 最长连续：全部历史（不受区间限制）
    let longest = 0;
    let run = 0;
    let prev = null;
    dates.forEach((d) => {
      if (prev !== null && dayMs(d) - dayMs(prev) === 86400000) run++;
      else run = 1;
      if (run > longest) longest = run;
      prev = d;
    });

    return { count: inRange.length, current, longest, dates: inRange };
  }

  /**
   * 记数统计
   * - 区间指标：首条、末条、变化（末 − 首）、最高、最低、平均
   * - 最新一次：全部历史里日期最大的一条（同日取 updatedAt 最新）
   */
  function numberStats(logs, start, end) {
    const byDate = (a, b) => {
      if (a.date !== b.date) return a.date < b.date ? -1 : 1;
      return (a.updatedAt || 0) - (b.updatedAt || 0);
    };
    const all = logs.slice().sort(byDate);
    const inRange = all.filter((l) => l.date >= start && l.date <= end);
    const latest = all.length ? all[all.length - 1] : null;

    if (!inRange.length) {
      return {
        count: 0, points: [], latest,
        first: null, last: null, change: null,
        max: null, min: null, avg: null, maxDate: null, minDate: null
      };
    }

    let maxV = inRange[0].value;
    let minV = inRange[0].value;
    let maxDate = inRange[0].date;
    let minDate = inRange[0].date;
    let sum = 0;
    inRange.forEach((l) => {
      const v = l.value;
      sum += v;
      if (v > maxV) { maxV = v; maxDate = l.date; }
      if (v < minV) { minV = v; minDate = l.date; }
    });

    const first = inRange[0];
    const last = inRange[inRange.length - 1];

    return {
      count: inRange.length,
      points: inRange,
      latest,
      first,
      last,
      change: inRange.length < 2 ? null : round2(last.value - first.value),
      max: maxV,
      min: minV,
      avg: sum / inRange.length,
      maxDate,
      minDate
    };
  }

  /**
   * 记账统计（金额一律换算成"分"做整数累加，展示时再除以 100）
   * @param {Array} logs 该事项的全部记账记录
   */
  function moneyStats(logs, start, end) {
    const inRange = logs.filter((l) => l.date >= start && l.date <= end);
    const toCents = (n) => Math.round(n * 100);
    let incomeC = 0;
    let expenseC = 0;
    const maps = { expense: new Map(), income: new Map() };

    inRange.forEach((l) => {
      const cents = toCents(l.amount);
      if (l.kind === 'income') incomeC += cents;
      else if (l.kind === 'expense') expenseC += cents;
      const m = maps[l.kind];
      if (!m) return;
      m.set(l.categoryId, (m.get(l.categoryId) || 0) + cents);
    });

    function rowsFor(kind) {
      const total = kind === 'income' ? incomeC : expenseC;
      return [...maps[kind].entries()]
        .map(([categoryId, cents]) => ({
          categoryId,
          cents,
          pct: total > 0 ? cents / total : 0
        }))
        .sort((a, b) => b.cents - a.cents);
    }

    return {
      count: inRange.length,
      incomeC,
      expenseC,
      balanceC: incomeC - expenseC,
      rows: { expense: rowsFor('expense'), income: rowsFor('income') }
    };
  }

  /**
   * 账本支出趋势
   * @param {Array} logs 该账本全部记录
   * @param {string} start 区间起（含）
   * @param {string} end 区间止（含）
   * @param {string} grain "day"（按日）| "month"（按月）
   * @returns {{grain:string, points:Array<{key:string,label:string,cents:number}>, totalCents:number}}
   * 只统计支出（kind === "expense"）；金额按"分"整数累加；区间内无记录的日期 / 月份也补 0 点
   */
  function spendTrend(logs, start, end, grain) {
    const isMonth = grain === 'month';
    const points = [];
    const index = new Map();
    if (isMonth) {
      const spansYears = start.slice(0, 4) !== end.slice(0, 4);
      let y = Number(start.slice(0, 4));
      let m = Number(start.slice(5, 7));
      const ey = Number(end.slice(0, 4));
      const em = Number(end.slice(5, 7));
      let guard = 0;
      while ((y < ey || (y === ey && m <= em)) && guard < 1200) {
        const key = y + '-' + pad2(m);
        const label = spansYears ? String(y).slice(2) + '/' + pad2(m) : m + '月';
        index.set(key, points.length);
        points.push({ key, label, cents: 0 });
        m++;
        if (m > 12) { m = 1; y++; }
        guard++;
      }
    } else {
      let cur = start;
      let guard = 0;
      while (cur <= end && guard < 3700) {
        const label = Number(cur.slice(5, 7)) + '/' + Number(cur.slice(8, 10));
        index.set(cur, points.length);
        points.push({ key: cur, label, cents: 0 });
        cur = addDays(cur, 1);
        guard++;
      }
    }
    let totalCents = 0;
    logs.forEach((l) => {
      if (!l || l.kind !== 'expense') return;
      if (l.date < start || l.date > end) return;
      const key = isMonth ? String(l.date).slice(0, 7) : l.date;
      const cents = Math.round(Number(l.amount) * 100);
      if (!isFinite(cents)) return;
      totalCents += cents;
      const idx = index.get(key);
      if (idx !== undefined) points[idx].cents += cents;
    });
    return { grain: isMonth ? 'month' : 'day', points, totalCents };
  }

  return { checkStats, numberStats, moneyStats, spendTrend, round2, addDays };
});
