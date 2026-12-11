    // Configuration
    const API_BASE = window.location.origin;
    const TOP_HITS_LIMIT = 3;
    const FEED_COUNT_KEY = 'feedItemCounts';
    const FEED_ORDER_KEY = 'feedOrder';
    const versionBadge = document.getElementById('versionBadge');
    let lastDashboardData = null;

    function renderVersionBadge(version) {
      if (!versionBadge) return;
      const normalized = (typeof version === 'string' && version.trim()) ? version.trim() : 'v?';
      versionBadge.textContent = normalized;
      versionBadge.title = `Deployed version: ${normalized}`;
    }

    // Helper: feed display preferences
    function loadFeedCountPrefs() {
      try {
        const raw = localStorage.getItem(FEED_COUNT_KEY);
        return raw ? JSON.parse(raw) : {};
      } catch (e) {
        console.warn('Failed to parse feed count prefs', e);
        return {};
      }
    }

    function saveFeedCountPrefs(prefs) {
      try {
        localStorage.setItem(FEED_COUNT_KEY, JSON.stringify(prefs));
      } catch (e) {
        console.warn('Failed to save feed count prefs', e);
      }
    }

    function getFeedCount(feedKey) {
      const prefs = loadFeedCountPrefs();
      const val = prefs[feedKey];
      return Number.isFinite(val) && val > 0 ? val : 10;
    }

    function setFeedCount(feedKey, count) {
      const prefs = loadFeedCountPrefs();
      prefs[feedKey] = count;
      saveFeedCountPrefs(prefs);
    }

    // Feed order and column helpers
    function loadFeedOrder() {
      try {
        const raw = localStorage.getItem(FEED_ORDER_KEY);
        return raw ? JSON.parse(raw) : {};
      } catch (e) {
        console.warn('Failed to parse feed order', e);
        return {};
      }
    }

    function saveFeedOrder(order) {
      try {
        localStorage.setItem(FEED_ORDER_KEY, JSON.stringify(order));
      } catch (e) {
        console.warn('Failed to save feed order', e);
      }
    }

    // Canonical display key for a feed group (also used for drag/drop order + prefs)
    function feedKey(group) {
      return group.source || group.category || 'Feed';
    }

    function normalizeFeedOrder(feedGroups) {
      const existing = loadFeedOrder();
      const keys = feedGroups.map(g => feedKey(g));
      const result = {};
      for (let i = 0; i < keys.length; i++) {
        const key = keys[i];
        result[key] = existing[key] !== undefined ? existing[key] : [Math.floor(i / Math.ceil(keys.length / 3)), i % Math.ceil(keys.length / 3)];
      }
      if (JSON.stringify(result) !== JSON.stringify(existing)) {
        saveFeedOrder(result);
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

    // Render feed card
    function renderFeedCard(feedKey, categoryName, categoryColor, items, siteUrl, itemCount, isMobile = false, topRatedMap = {}) {
      const feedItems = items
        .slice(0, itemCount)
        .map(item => {
          const ageMs = new Date() - new Date(item.publishedAt);
          let ageClass = '';
          if (ageMs > 24 * 60 * 60 * 1000) {
            ageClass = ' day_old';
          } else if (ageMs > 12 * 60 * 60 * 1000) {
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
          <div class="card feed-card" style="--accent: ${categoryColor}" data-feed-name="${escapeHtml(feedKey)}" data-column="0">
          <div class="feed-topline"></div>
          <div class="feed-titlebar"${draggableAttr}>
        <div>
          ${siteUrl ? `<a class="card-link feed-title-label" href="${escapeHtml(siteUrl)}" target="_blank" rel="noopener noreferrer">${escapeHtml(categoryName)}</a>` : `<span class="feed-title-label">${escapeHtml(categoryName)}</span>`}
        </div>
        <div>
          <select class="feed-count-select" data-feed-key="${escapeHtml(feedKey)}">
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
      if (!authState.authenticated) return;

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
      }).catch(() => {});
    }

    // Track clicks for ML feedback (left-click)
    function trackClick(event) {
      const anchor = event.target.closest('a[href^="http"]');
      if (anchor) {
        const card = anchor.closest('.feed-card');
        sendFeedback(anchor.textContent, anchor.href, card ? card.getAttribute('data-feed-name') : '');
      }
    }

    // Track middle-click for ML feedback
    function trackAuxClick(event) {
      if (event.button === 1) {
        const anchor = event.target.closest('a[href^="http"]');
        if (anchor) {
          const card = anchor.closest('.feed-card');
          sendFeedback(anchor.textContent, anchor.href, card ? card.getAttribute('data-feed-name') : '');
        }
      }
    }

    // Handle feed count changes
    function handleFeedCountChange(event) {
      const select = event.target.closest('.feed-count-select');
      if (!select) return;
      const feedKey = select.getAttribute('data-feed-key');
      const count = parseInt(select.value, 10);
      if (!feedKey || !Number.isFinite(count)) return;
      setFeedCount(feedKey, count);
      if (lastDashboardData) {
        renderLayout(lastDashboardData);
      }
    }

    // Drag-and-drop feed reordering across columns
    let dragFeedName = null;
    let dragFromCol = null;

    function showDropZones() {
      document.querySelectorAll('.drop-zone').forEach(z => z.classList.add('active'));
    }

    function hideDropZones() {
      document.querySelectorAll('.drop-zone').forEach(z => {
        z.classList.remove('active', 'drag-over');
      });
    }

    function handleFeedDragStart(event) {
      const header = event.target.closest('.feed-titlebar');
      if (!header) return;
      const card = header.closest('.feed-card');
      if (!card) return;
      dragFeedName = card.getAttribute('data-feed-name');
      dragFromCol = parseInt(card.getAttribute('data-column'), 10) || 0;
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
      dragFromCol = null;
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

    function handleFeedDrop(event) {
      const zone = event.target.closest('.drop-zone');
      const card = event.target.closest('.feed-card');
      if (!dragFeedName) return;
      event.preventDefault();

      const order = normalizeFeedOrder(lastDashboardData?.feeds || []);
      const feedGroups = lastDashboardData?.feeds || [];

      if (zone) {
        // Drop on drop-zone: move to target column, at the end
        const targetCol = parseInt(zone.getAttribute('data-column'), 10);
        if (Number.isFinite(targetCol)) {
          const colFeeds = feedGroups.filter(f => {
            const name = feedKey(f);
            const pos = order[name] || [0, 0];
            return pos[0] === targetCol;
          });
          const maxPos = Math.max(...colFeeds.map(f => {
            const name = feedKey(f);
            return order[name][1];
          }), -1);
          order[dragFeedName] = [targetCol, maxPos + 1];
          saveFeedOrder(order);
          if (lastDashboardData) renderLayout(lastDashboardData);
        }
      } else if (card) {
        // Drop on card: insert before target (reorder within or across columns)
        const targetName = card.getAttribute('data-feed-name');
        if (targetName && targetName !== dragFeedName) {
          const targetPos = order[targetName] || [0, 0];
          const targetCol = targetPos[0];
          
          // Find all feeds in target column and shift positions
          const colFeeds = feedGroups
            .map(f => feedKey(f))
            .filter(name => {
              const pos = order[name] || [0, 0];
              return pos[0] === targetCol;
            })
            .sort((a, b) => (order[a][1] || 0) - (order[b][1] || 0));
          
          // Shift all feeds at or after target position
          for (const name of colFeeds) {
            if (name !== dragFeedName) {
              const pos = order[name] || [targetCol, 0];
              if (pos[1] >= targetPos[1]) {
                order[name] = [targetCol, pos[1] + 1];
              }
            }
          }
          
          order[dragFeedName] = [targetCol, targetPos[1]];
          saveFeedOrder(order);
          if (lastDashboardData) renderLayout(lastDashboardData);
        }
      }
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
      const columns = [[], [], []];
      
      for (const group of feedGroups) {
        const name = feedKey(group);
        let pos = feedOrder[name];
        if (!Array.isArray(pos) || pos.length < 2) {
          // Initialize if missing or invalid
          feedOrder[name] = [0, 0];
          pos = feedOrder[name];
        }
        const colIndex = Math.max(0, Math.min(2, pos[0]));
        if (!columns[colIndex]) columns[colIndex] = [];
        columns[colIndex].push({ group, position: pos[1] });
      }

      // Sort within each column by position
      for (let i = 0; i < 3; i++) {
        if (columns[i]) {
          columns[i].sort((a, b) => a.position - b.position);
        }
      }

      let html = '';

      // Feed cards organized by column with drop-zones
      html += '<div class="feeds-masonry">';
      for (let colIndex = 0; colIndex < 3; colIndex++) {
        html += `<div class="feed-column" data-column="${colIndex}">`;
        if (columns[colIndex]) {
          for (const item of columns[colIndex]) {
            const group = item.group;
            const items = group.items || [];
            const name = feedKey(group);
            const color = group.color || '#4ba6cd';
            const key = feedKey(group);
            const itemCount = getFeedCount(key);
            const feedHtml = renderFeedCard(key, name, color, items, group.siteUrl, itemCount, isMobile, topRatedMap);
            const feedWithCol = feedHtml.replace(/data-column="0"/, `data-column="${colIndex}"`);
            html += feedWithCol;
          }
        }
        if (!isMobile) {
          html += `<div class="drop-zone" data-column="${colIndex}">Drop here</div>`;
        }
        html += '</div>';
      }
      html += '</div>';

      // Handle empty state
      if (!html.includes('card')) {
        html = '<div class="loading">No data available yet. Please check your API key and feed URLs.</div>';
      }

      layout.innerHTML = html;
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
        const existingError = document.getElementById('errorOverlay');
        if (existingError) existingError.remove();
      } catch (error) {
        console.error('Failed to load dashboard:', error);
        
        // Show error overlay but keep old data visible
        const existingError = document.getElementById('errorOverlay');
        if (existingError) existingError.remove();
        
        const errorOverlay = document.createElement('div');
        errorOverlay.id = 'errorOverlay';
        errorOverlay.className = 'error-overlay';
        errorOverlay.innerHTML = `
          <div class="error-overlay-header">
            <div class="error-overlay-title">⚠️ Failed to refresh dashboard</div>
            <button class="error-overlay-close">×</button>
          </div>
          <div class="error-overlay-content">
            <strong>${error.message}</strong><br/>
            ${lastDashboardData ? 'Showing cached data. Will retry in 5 minutes.' : 'Please check:'}
            ${!lastDashboardData ? `
            <ul>
              <li>config.yaml is properly configured</li>
              <li>RSS feed URLs are accessible</li>
            </ul>
            ` : ''}
          </div>
        `;
        // CSP-safe close button binding (inline onclick is blocked by script-src 'self')
        errorOverlay.querySelector('.error-overlay-close')
          .addEventListener('click', () => errorOverlay.remove());
        document.body.appendChild(errorOverlay);
        
        // Auto-dismiss after 10 seconds if there's cached data
        if (lastDashboardData) {
          setTimeout(() => {
            if (errorOverlay.parentElement) errorOverlay.remove();
          }, 10000);
        }
      }
    }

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

    // PWA: register the service worker at root scope so /sw.js controls the
    // whole app (manifest start_url/scope are "/").
    if ('serviceWorker' in navigator) {
      window.addEventListener('load', () => {
        navigator.serviceWorker.register('/sw.js', { updateViaCache: 'none' }).catch((err) => {
          console.warn('Service worker registration failed', err);
        });
      });
    }

    // Boot: render now and auto-refresh every 5 minutes. Kept here (rather
    // than in admin.js) so a failure in the admin wiring can never leave the
    // page stuck on the loading placeholder.
    renderDashboard();
    setInterval(renderDashboard, 5 * 60 * 1000);

    // Watchdog: if we're still on the loading placeholder after 8s (e.g. the
    // fetch hangs or this script never finished evaluating), surface a visible
    // error instead of spinning forever.
    setTimeout(() => {
      if (lastDashboardData) return;
      const loading = layout.querySelector('.loading');
      if (!loading) return;
      loading.innerHTML =
        '<div class="loading-error">Dashboard didn\'t load. ' +
        'Check your connection, then reload the page.' +
        '<br/><small>Open the browser console for details.</small></div>';
    }, 8000);
