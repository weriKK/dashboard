// ================= DASHBOARD =================
(function () {
  'use strict';

  window.Dashboard = window.Dashboard || {};
  const D = window.Dashboard;

  // Configuration
  const API_BASE = D.API_BASE; // defined by auth.js, which loads first
  const TOP_HITS_LIMIT = 3;
  const FEED_COUNT_KEY = 'feedItemCounts';
  const FEED_ORDER_KEY = 'feedOrder';
  const COLUMN_COUNT = 3;
  const REFRESH_MS = 5 * 60 * 1000;
  const OVERLAY_MS = 10000;
  const WATCHDOG_MS = 8000;
  const DAY_MS = 24 * 60 * 60 * 1000;
  const HALF_DAY_MS = 12 * 60 * 60 * 1000;
  const DEFAULT_FEED_COUNT = 10;
  const DEFAULT_FEED_COLOR = '#4ba6cd';
  const versionBadge = document.getElementById('versionBadge');
  let lastDashboardData = null;

  // Shared across files via the Dashboard namespace (auth.js, admin.js).
  D.DEFAULT_FEED_COLOR = DEFAULT_FEED_COLOR;

  function renderVersionBadge(version) {
    if (!versionBadge) return;
    const normalized = (typeof version === 'string' && version.trim()) ? version.trim() : 'v?';
    versionBadge.textContent = normalized;
    versionBadge.title = `Deployed version: ${normalized}`;
  }
  D.renderVersionBadge = renderVersionBadge;

  // Generic localStorage helpers (JSON values, safe fallback on parse errors)
  function loadJson(key, fallback) {
    try {
      const raw = localStorage.getItem(key);
      return raw ? JSON.parse(raw) : fallback;
    } catch (e) {
      console.warn(`Failed to parse ${key}`, e);
      return fallback;
    }
  }

  function saveJson(key, value) {
    try {
      localStorage.setItem(key, JSON.stringify(value));
    } catch (e) {
      console.warn(`Failed to save ${key}`, e);
    }
  }

  function getFeedCount(key) {
    const prefs = loadJson(FEED_COUNT_KEY, {});
    const val = prefs[key];
    return Number.isFinite(val) && val > 0 ? val : DEFAULT_FEED_COUNT;
  }

  function setFeedCount(key, count) {
    const prefs = loadJson(FEED_COUNT_KEY, {});
    prefs[key] = count;
    saveJson(FEED_COUNT_KEY, prefs);
  }

  // Feed order and column helpers
  // Canonical display key for a feed group (also used for drag/drop order + prefs)
  function feedKey(group) {
    return group.source || group.category || 'Feed';
  }

  function normalizeFeedOrder(feedGroups) {
    const existing = loadJson(FEED_ORDER_KEY, {});
    const keys = feedGroups.map(g => feedKey(g));
    const perColumn = Math.ceil(keys.length / COLUMN_COUNT);
    const result = {};
    for (let i = 0; i < keys.length; i++) {
      const key = keys[i];
      result[key] = existing[key] === undefined ? [Math.floor(i / perColumn), i % perColumn] : existing[key];
    }
    if (JSON.stringify(result) !== JSON.stringify(existing)) {
      saveJson(FEED_ORDER_KEY, result);
    }
    return result;
  }

  function buildTopRatedMap(topRatedItems, allVisibleLinks) {
    const topRatedMap = {};
    if (!Array.isArray(topRatedItems)) return topRatedMap;

    // Scan ranked items until we find TOP_HITS_LIMIT that match visible feed items
    let rank = 0;
    for (let i = 0; i < topRatedItems.length && rank < TOP_HITS_LIMIT; i++) {
      const item = topRatedItems[i];
      if (!item || !item.link) continue;
      if (topRatedMap[item.link]) continue;
      if (!allVisibleLinks.has(item.link)) continue;
      rank++;
      topRatedMap[item.link] = {
        rank: rank,
        score: Math.round((item.score || 0) * 100),
      };
    }

    return topRatedMap;
  }

  // Shared formatting helpers (admin.js consumes these via the namespace)
  function escapeHtml(str) {
    return String(str ?? '').replace(/[&<>"']/g, c => ({
      '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
    }[c]));
  }
  D.escapeHtml = escapeHtml;

  function fmtRelTime(isoString) {
    if (!isoString) return '—';
    const date = new Date(isoString);
    if (isNaN(date)) return '—';
    const diff = date - new Date();
    const abs = Math.abs(diff);
    const mins = Math.round(abs / 60000);
    let text;
    if (mins < 60) text = `${mins}m`;
    else if (mins < 1440) text = `${Math.round(mins / 60)}h`;
    else text = `${Math.round(mins / 1440)}d`;
    return diff <= 0 ? `${text} ago` : `in ${text}`;
  }
  D.fmtRelTime = fmtRelTime;

  // Render feed card
  function renderFeedCard(feedName, categoryName, categoryColor, items, siteUrl, itemCount, isMobile = false, topRatedMap = {}) {
    const feedItems = items
      .slice(0, itemCount)
      .map(item => {
        const ageMs = new Date() - new Date(item.publishedAt);
        let ageClass = '';
        if (ageMs > DAY_MS) {
          ageClass = ' day_old';
        } else if (ageMs > HALF_DAY_MS) {
          ageClass = ' half_day_old';
        }
        const age = fmtRelTime(item.publishedAt);
        const topRated = topRatedMap[item.link];
        const topRatedClass = topRated ? ' top-rated-item' : '';
        const topRatedBadge = topRated
          ? `<span class="top-rated-badge" title="Top ${topRated.rank} rated · ${topRated.score}%">Top ${topRated.rank}</span>`
          : '';
        return `<li class="${topRatedClass.trim()}"><a href="${escapeHtml(item.link)}" target="_blank" rel="noopener noreferrer" class="${ageClass}">${escapeHtml(item.title)}</a><div class="item-meta-right">${topRatedBadge}<span class="age">${age}</span></div></li>`;
      })
      .join('');

    const draggableAttr = isMobile ? '' : ' draggable="true"';

    return `
        <div class="card feed-card" style="--accent: ${categoryColor}" data-feed-name="${escapeHtml(feedName)}" data-column="0">
        <div class="feed-topline"></div>
        <div class="feed-titlebar"${draggableAttr}>
      <div>
        ${siteUrl ? `<a class="card-link feed-title-label" href="${escapeHtml(siteUrl)}" target="_blank" rel="noopener noreferrer">${escapeHtml(categoryName)}</a>` : `<span class="feed-title-label">${escapeHtml(categoryName)}</span>`}
      </div>
      <div>
        <select class="feed-count-select" data-feed-key="${escapeHtml(feedName)}">
          ${[3, 4, 5, 6, 7, 8, 9, 10, 15, 20].map(n => `<option value="${n}" ${n === itemCount ? 'selected' : ''}>${n} items</option>`).join('')}
        </select>
      </div>
    </div>
    <ul class="card-content">
      ${feedItems || '<li class="loading">Loading feed...</li>'}
    </ul>
  </div>
`;
  }

  function sendFeedback(title, link, source) {
    // Only send when the user enabled click reporting in the admin console
    // AND has a valid session. Otherwise no request is made at all.
    if (localStorage.getItem('dashboardClickReporting') !== '1') return;
    if (!D.authState || !D.authState.authenticated) return;

    const body = JSON.stringify({
      itemTitle: title,
      itemLink: link,
      category: 'user_click',
      source: source || '',
    });

    fetch(`${API_BASE}/api/feedback`, {
      method: 'POST',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body,
      keepalive: true,
    }).catch(() => {}); // fire-and-forget: feedback loss is acceptable and must never block navigation
  }

  // Track clicks for ML feedback (left-click and middle-click share one path)
  function reportClick(event) {
    const anchor = event.target.closest('a[href^="http"]');
    if (!anchor) return;
    const card = anchor.closest('.feed-card');
    sendFeedback(anchor.textContent, anchor.href, card ? card.getAttribute('data-feed-name') : '');
  }

  function trackClick(event) {
    reportClick(event);
  }

  function trackAuxClick(event) {
    if (event.button === 1) reportClick(event);
  }

  // Handle feed count changes
  function handleFeedCountChange(event) {
    const select = event.target.closest('.feed-count-select');
    if (!select) return;
    const selectedKey = select.getAttribute('data-feed-key');
    const count = parseInt(select.value, 10);
    if (!selectedKey || !Number.isFinite(count)) return;
    setFeedCount(selectedKey, count);
    if (lastDashboardData) {
      renderLayout(lastDashboardData);
    }
  }

  // Drag-and-drop feed reordering across columns
  let dragFeedName = null;

  function showDropZones() {
    for (const z of document.querySelectorAll('.drop-zone')) z.classList.add('active');
  }

  function hideDropZones() {
    for (const z of document.querySelectorAll('.drop-zone')) {
      z.classList.remove('active', 'drag-over');
    }
  }

  function handleFeedDragStart(event) {
    const header = event.target.closest('.feed-titlebar');
    if (!header) return;
    const card = header.closest('.feed-card');
    if (!card) return;
    dragFeedName = card.getAttribute('data-feed-name');
    event.dataTransfer.effectAllowed = 'move';
    event.dataTransfer.setData('text/plain', dragFeedName);
    card.classList.add('dragging');
    showDropZones();
  }

  function handleFeedDragEnd(event) {
    const card = event.target.closest('.feed-card');
    if (card) card.classList.remove('dragging');
    hideDropZones();
    dragFeedName = null;
  }

  function handleFeedDragOver(event) {
    const zone = event.target.closest('.drop-zone');
    const card = event.target.closest('.feed-card');
    if (zone) {
      event.preventDefault();
      event.dataTransfer.dropEffect = 'move';
      zone.classList.add('drag-over');
    } else if (card && card.getAttribute('data-feed-name') !== dragFeedName) {
      event.preventDefault();
      event.dataTransfer.dropEffect = 'move';
      card.classList.add('drag-over');
    }
  }

  function handleFeedDragLeave(event) {
    const zone = event.target.closest('.drop-zone');
    const card = event.target.closest('.feed-card');
    if (zone) zone.classList.remove('drag-over');
    if (card) card.classList.remove('drag-over');
  }

  // Drop on a drop-zone: move the dragged feed to the target column, at the end
  function dropFeedInZone(zone, order, feedGroups) {
    const targetCol = parseInt(zone.getAttribute('data-column'), 10);
    if (!Number.isFinite(targetCol)) return;
    const colFeeds = feedGroups.filter(f => (order[feedKey(f)] || [0, 0])[0] === targetCol);
    const maxPos = Math.max(...colFeeds.map(f => order[feedKey(f)][1]), -1);
    order[dragFeedName] = [targetCol, maxPos + 1];
  }

  // Drop on a card: insert the dragged feed before the target, shifting the
  // rest of the target column down
  function insertFeedBeforeCard(card, order, feedGroups) {
    const targetName = card.getAttribute('data-feed-name');
    if (!targetName || targetName === dragFeedName) return;
    const targetPos = order[targetName] || [0, 0];
    const targetCol = targetPos[0];

    const colFeeds = feedGroups
      .map(f => feedKey(f))
      .filter(name => (order[name] || [0, 0])[0] === targetCol)
      .sort((a, b) => (order[a][1] || 0) - (order[b][1] || 0));

    for (const name of colFeeds) {
      if (name !== dragFeedName) {
        const pos = order[name] || [targetCol, 0];
        if (pos[1] >= targetPos[1]) {
          order[name] = [targetCol, pos[1] + 1];
        }
      }
    }

    order[dragFeedName] = [targetCol, targetPos[1]];
  }

  function handleFeedDrop(event) {
    if (!dragFeedName) return;
    const zone = event.target.closest('.drop-zone');
    const card = event.target.closest('.feed-card');
    if (!zone && !card) return;
    event.preventDefault();

    const order = normalizeFeedOrder(lastDashboardData?.feeds || []);
    const feedGroups = lastDashboardData?.feeds || [];
    if (zone) {
      dropFeedInZone(zone, order, feedGroups);
    } else {
      insertFeedBeforeCard(card, order, feedGroups);
    }
    saveJson(FEED_ORDER_KEY, order);
    if (lastDashboardData) renderLayout(lastDashboardData);
  }

  // Distribute feed groups into columns per the stored order
  function buildColumns(feedGroups, feedOrder) {
    const columns = Array.from({ length: COLUMN_COUNT }, () => []);
    for (const group of feedGroups) {
      const name = feedKey(group);
      let pos = feedOrder[name];
      if (!Array.isArray(pos) || pos.length < 2) {
        // Initialize if missing or invalid
        feedOrder[name] = [0, 0];
        pos = feedOrder[name];
      }
      const colIndex = Math.max(0, Math.min(COLUMN_COUNT - 1, pos[0]));
      columns[colIndex].push({ group, position: pos[1] });
    }
    for (let i = 0; i < COLUMN_COUNT; i++) {
      columns[i].sort((a, b) => a.position - b.position);
    }
    return columns;
  }

  // Render columns of feed cards with drop-zones (desktop only)
  function renderColumns(columns, isMobile, topRatedMap) {
    let html = '<div class="feeds-masonry">';
    for (let colIndex = 0; colIndex < COLUMN_COUNT; colIndex++) {
      html += `<div class="feed-column" data-column="${colIndex}">`;
      for (const item of columns[colIndex]) {
        const group = item.group;
        const items = group.items || [];
        const key = feedKey(group);
        const color = group.color || DEFAULT_FEED_COLOR;
        const itemCount = getFeedCount(key);
        const feedHtml = renderFeedCard(key, key, color, items, group.siteUrl, itemCount, isMobile, topRatedMap);
        const feedWithCol = feedHtml.replace(/data-column="0"/, `data-column="${colIndex}"`);
        html += feedWithCol;
      }
      if (!isMobile) {
        html += `<div class="drop-zone" data-column="${colIndex}">Drop here</div>`;
      }
      html += '</div>';
    }
    html += '</div>';
    return html;
  }

  // Render layout from data (uses cached data on preference changes)
  function renderLayout(data) {
    if (!data) return;

    const isMobile = window.matchMedia('(max-width: 768px)').matches;

    const feedGroups = data.feeds || [];
    const topRatedItems = data.topRated || [];

    // Collect all visible item links across all feeds so badge mapping
    // can skip ranked items that aren't currently shown on screen
    const allVisibleLinks = new Set();
    for (const group of feedGroups) {
      const key = feedKey(group);
      const itemCount = getFeedCount(key);
      const items = group.items || [];
      for (let i = 0; i < itemCount && i < items.length; i++) {
        if (items[i].link) allVisibleLinks.add(items[i].link);
      }
    }

    const topRatedMap = buildTopRatedMap(topRatedItems, allVisibleLinks);

    const feedOrder = normalizeFeedOrder(feedGroups);
    const columns = buildColumns(feedGroups, feedOrder);

    const cardCount = columns.reduce((sum, col) => sum + col.length, 0);
    const html = cardCount > 0
      ? renderColumns(columns, isMobile, topRatedMap)
      : '<div class="loading">No data available yet. Please check your API key and feed URLs.</div>';

    // Safe: every interpolation in `html` passes through escapeHtml.
    // Parsed via DOMParser (not innerHTML) so the assignment carries no XSS risk.
    const parsed = new DOMParser().parseFromString(html, 'text/html');
    layout.replaceChildren(...Array.from(parsed.body.childNodes));
  }

  function removeErrorOverlay() {
    const existingError = document.getElementById('errorOverlay');
    if (existingError) existingError.remove();
  }

  // Main render function (fetch + render)
  async function renderDashboard() {
    try {
      const response = await fetch(`${API_BASE}/api/dashboard`);
      if (!response.ok) throw new Error(`HTTP ${response.status}`);

      const data = await response.json();

      lastDashboardData = data;
      renderVersionBadge(data.version);
      renderLayout(data);

      // Remove any existing error overlay on success
      removeErrorOverlay();
    } catch (error) {
      console.error('Failed to load dashboard:', error);

      // Show error overlay but keep old data visible
      removeErrorOverlay();

      const errorOverlay = document.createElement('div');
      errorOverlay.id = 'errorOverlay';
      errorOverlay.className = 'error-overlay';

      const header = document.createElement('div');
      header.className = 'error-overlay-header';
      const title = document.createElement('div');
      title.className = 'error-overlay-title';
      title.textContent = '⚠️ Failed to refresh dashboard';
      const closeBtn = document.createElement('button');
      closeBtn.className = 'error-overlay-close';
      closeBtn.textContent = '×';
      header.appendChild(title);
      header.appendChild(closeBtn);

      const content = document.createElement('div');
      content.className = 'error-overlay-content';
      const strong = document.createElement('strong');
      strong.textContent = error.message;
      content.appendChild(strong);
      content.appendChild(document.createElement('br'));
      content.appendChild(document.createTextNode(
        lastDashboardData ? 'Showing cached data. Will retry in 5 minutes.' : 'Please check:'
      ));
      if (!lastDashboardData) {
        const list = document.createElement('ul');
        for (const text of ['config.yaml is properly configured', 'RSS feed URLs are accessible']) {
          const li = document.createElement('li');
          li.textContent = text;
          list.appendChild(li);
        }
        content.appendChild(list);
      }

      errorOverlay.appendChild(header);
      errorOverlay.appendChild(content);
      closeBtn.addEventListener('click', () => errorOverlay.remove());
      document.body.appendChild(errorOverlay);

      // Auto-dismiss after OVERLAY_MS if there's cached data
      if (lastDashboardData) {
        setTimeout(() => {
          if (errorOverlay.parentElement) errorOverlay.remove();
        }, OVERLAY_MS);
      }
    }
  }
  D.renderDashboard = renderDashboard;

  const layout = document.getElementById('layout');

  // Event listeners (set once)
  layout.addEventListener('click', trackClick);
  layout.addEventListener('auxclick', trackAuxClick);
  layout.addEventListener('change', handleFeedCountChange);
  layout.addEventListener('dragstart', handleFeedDragStart);
  layout.addEventListener('dragend', handleFeedDragEnd);
  layout.addEventListener('dragover', handleFeedDragOver);
  layout.addEventListener('dragleave', handleFeedDragLeave);
  layout.addEventListener('drop', handleFeedDrop);

  // Re-render on viewport change so drag/drop UI toggles with breakpoints
  const mobileQuery = window.matchMedia('(max-width: 768px)');
  mobileQuery.addEventListener('change', () => {
    if (lastDashboardData) {
      renderLayout(lastDashboardData);
    }
  });

  // Boot: render now and auto-refresh every REFRESH_MS. Kept here (rather
  // than in admin.js) so a failure in the admin wiring can never leave the
  // page stuck on the loading placeholder.
  renderDashboard();
  setInterval(renderDashboard, REFRESH_MS);

  // Watchdog: if we're still on the loading placeholder after WATCHDOG_MS (e.g. the
  // fetch hangs or this script never finished evaluating), surface a visible
  // error instead of spinning forever.
  setTimeout(() => {
    if (lastDashboardData) return;
    const loading = layout.querySelector('.loading');
    if (!loading) return;
    const box = document.createElement('div');
    box.className = 'loading-error';
    box.appendChild(document.createTextNode(
      "Dashboard didn't load. Check your connection, then reload the page."
    ));
    box.appendChild(document.createElement('br'));
    const hint = document.createElement('small');
    hint.textContent = 'Open the browser console for details.';
    box.appendChild(hint);
    loading.replaceChildren(box);
  }, WATCHDOG_MS);
})();