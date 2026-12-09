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

    function normalizeFeedOrder(feedGroups) {
      const existing = loadFeedOrder();
      const keys = feedGroups.map(g => g.source || g.category || 'Feed');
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

    // Helper: humanize age
    function humanizeAge(isoString) {
      const date = new Date(isoString);
      const now = new Date();
      const diff = now - date;

      const minutes = Math.floor(diff / 60000);
      if (minutes < 60) return `${minutes}m`;

      const hours = Math.floor(diff / 3600000);
      if (hours < 24) return `${hours}h`;

      const days = Math.floor(diff / 86400000);
      return `${days}d`;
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
          const age = humanizeAge(item.publishedAt);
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
            const name = f.source || f.category || 'Feed';
            const pos = order[name] || [0, 0];
            return pos[0] === targetCol;
          });
          const maxPos = Math.max(...colFeeds.map(f => {
            const name = f.source || f.category || 'Feed';
            return order[name][1];
          }), -1);
          order[dragFeedName] = [targetCol, maxPos + 1];
          console.log('Drop on zone:', dragFeedName, 'moved to col', targetCol, 'pos', maxPos + 1);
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
            .map(f => f.source || f.category || 'Feed')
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
          console.log('Drop on card:', dragFeedName, 'moved before', targetName, 'to col', targetCol, 'pos', targetPos[1]);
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
        const feedKey = group.source || group.category || 'Feed';
        const itemCount = getFeedCount(feedKey);
        const items = group.items || [];
        for (let i = 0; i < itemCount && i < items.length; i++) {
          if (items[i].link) allVisibleLinks.add(items[i].link);
        }
      }

      const topRatedMap = buildTopRatedMap(topRatedItems, allVisibleLinks);

      const feedOrder = normalizeFeedOrder(feedGroups);
      const columns = [[], [], []];
      
      for (const group of feedGroups) {
        const name = group.source || group.category || 'Feed';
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
            const name = group.source || group.category || 'Feed';
            const color = group.color || '#4ba6cd';
            const feedKey = group.source || name;
            const itemCount = getFeedCount(feedKey);
            const feedHtml = renderFeedCard(feedKey, name, color, items, group.siteUrl, itemCount, isMobile, topRatedMap);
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
            <button class="error-overlay-close" onclick="this.parentElement.parentElement.remove()">×</button>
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



    // ================= AUTHENTICATION =================
    // Passkey-only, session-cookie based. Login and enrollment happen in the
    // settings panel; the cookie is HttpOnly so no secret lives in JS storage.

    const authState = { authenticated: false, hasPasskeys: false };

    const settingsPanel = document.getElementById('settingsPanel');
    const settingsStatus = document.getElementById('settingsStatus');
    const authLoggedOut = document.getElementById('authLoggedOut');
    const authLoggedIn = document.getElementById('authLoggedIn');
    const passkeyLoginBtn = document.getElementById('passkeyLoginBtn');
    const enrollTokenInput = document.getElementById('enrollTokenInput');

    function setSettingsStatus(text, kind) {
      settingsStatus.textContent = text;
      settingsStatus.style.color = kind === 'error' ? '#ff6b6b' : '#9ee7ff';
      if (text) setTimeout(() => { settingsStatus.textContent = ''; }, 3000);
    }

    function renderAuthUi() {
      authLoggedOut.hidden = authState.authenticated;
      authLoggedIn.hidden = !authState.authenticated;
      passkeyLoginBtn.hidden = !authState.hasPasskeys;
      if (authState.authenticated && typeof adminData !== 'undefined') {
        // keep admin console in sync if it is open
        const overlay = document.getElementById('adminOverlay');
        if (overlay && !overlay.hidden && !adminData) loadAdminData();
      }
    }

    async function refreshAuthState() {
      try {
        const resp = await fetch(`${API_BASE}/api/auth/session`, { credentials: 'include' });
        const data = await resp.json();
        authState.authenticated = !!data.authenticated;
        authState.hasPasskeys = !!data.hasPasskeys;
      } catch (e) {
        authState.authenticated = false;
        authState.hasPasskeys = false;
      }
      renderAuthUi();
    }

    async function logout() {
      try {
        await fetch(`${API_BASE}/api/auth/logout`, { method: 'POST', credentials: 'include' });
      } catch (e) { /* ignore */ }
      adminData = null;
      await refreshAuthState();
      setSettingsStatus('Signed out', 'ok');
    }

    document.getElementById('settingsGear').addEventListener('click', () => {
      settingsPanel.classList.toggle('visible');
      if (settingsPanel.classList.contains('visible')) {
        refreshAuthState();
        if (!authState.authenticated && authState.hasPasskeys) passkeyLoginBtn.focus();
      }
    });

    document.getElementById('logoutBtn').addEventListener('click', logout);
    passkeyLoginBtn.addEventListener('click', () => passkeyLogin(setSettingsStatus));

    // Passkey enrollment authorized by a one-time enrollment token.
    document.getElementById('enrollTokenBtn').addEventListener('click', async () => {
      const token = enrollTokenInput.value.trim();
      if (!token) { setSettingsStatus('Paste the enrollment token first', 'error'); return; }
      try {
        const beginResp = await fetch(`${API_BASE}/api/auth/enroll/begin`, {
          method: 'POST', credentials: 'include',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ token }),
        });
        if (beginResp.status === 429) { setSettingsStatus('Too many attempts — wait a minute', 'error'); return; }
        if (!beginResp.ok) { setSettingsStatus('Invalid or expired token', 'error'); return; }
        const begin = await beginResp.json();
        const cred = await navigator.credentials.create({ publicKey: toPublicKeyOptions(begin.publicKey) });
        const finishResp = await fetch(`${API_BASE}/api/auth/enroll/finish`, {
          method: 'POST', credentials: 'include',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ token, challengeId: begin.challengeId, credential: credentialToJSON(cred) }),
        });
        if (!finishResp.ok) { setSettingsStatus('Enrollment rejected — token may be used up', 'error'); return; }
        enrollTokenInput.value = '';
        await refreshAuthState();
        setSettingsStatus('✓ Passkey enrolled — signed in', 'ok');
      } catch (e) {
        setSettingsStatus('Enrollment failed: ' + e.message, 'error');
      }
    });

    // Close panel
    document.getElementById('closeBtnSettings').addEventListener('click', () => {
      settingsPanel.classList.remove('visible');
    });

    // Close panel/overlay on Escape
    document.addEventListener('keydown', (e) => {
      if (e.code !== 'Escape') return;
      const overlay = document.getElementById('adminOverlay');
      if (overlay && !overlay.hidden) {
        overlay.hidden = true;
        return;
      }
      if (settingsPanel.classList.contains('visible')) {
        settingsPanel.classList.remove('visible');
      }
    });

    // ================= WEBAUTHN HELPERS =================

    function b64urlToBuffer(b64url) {
      const pad = b64url + '='.repeat((4 - (b64url.length % 4)) % 4);
      const bin = atob(pad.replace(/-/g, '+').replace(/_/g, '/'));
      const buf = new Uint8Array(bin.length);
      for (let i = 0; i < bin.length; i++) buf[i] = bin.charCodeAt(i);
      return buf.buffer;
    }

    function bufferToB64url(buffer) {
      const bytes = new Uint8Array(buffer);
      let bin = '';
      for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
      return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
    }

    // Convert server-published PublicKey credential options (base64url strings)
    // into the ArrayBuffer form navigator.credentials expects.
    function toPublicKeyOptions(options) {
      // Server sends the full { publicKey: {...} } envelope; unwrap if present.
      const pk = JSON.parse(JSON.stringify(options.publicKey || options));
      pk.challenge = b64urlToBuffer(pk.challenge);
      if (pk.user) pk.user.id = b64urlToBuffer(pk.user.id);
      for (const listName of ['excludeCredentials', 'allowCredentials']) {
        if (Array.isArray(pk[listName])) {
          pk[listName] = pk[listName].map(c => ({ ...c, id: b64urlToBuffer(c.id) }));
        }
      }
      return pk;
    }

    // Convert a navigator.credentials result into the JSON shape the server
    // (go-webauthn) expects.
    function credentialToJSON(cred) {
      const resp = cred.response;
      const out = {
        id: cred.id,
        rawId: bufferToB64url(cred.rawId),
        type: cred.type,
        clientExtensionResults: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {},
        response: {},
      };
      if (cred.authenticatorAttachment) out.authenticatorAttachment = cred.authenticatorAttachment;
      if (resp.clientDataJSON) out.response.clientDataJSON = bufferToB64url(resp.clientDataJSON);
      if (resp.attestationObject) out.response.attestationObject = bufferToB64url(resp.attestationObject);
      if (resp.authenticatorData) out.response.authenticatorData = bufferToB64url(resp.authenticatorData);
      if (resp.signature) out.response.signature = bufferToB64url(resp.signature);
      if (resp.userHandle) out.response.userHandle = bufferToB64url(resp.userHandle);
      return out;
    }

    async function passkeyLogin(setStatus) {
      try {
        const beginResp = await fetch(`${API_BASE}/api/auth/passkey/login/begin`, {
          method: 'POST', credentials: 'include',
          headers: { 'Content-Type': 'application/json' }, body: '{}',
        });
        if (!beginResp.ok) { setStatus('Passkey login not available', 'error'); return; }
        const begin = await beginResp.json();
        const cred = await navigator.credentials.get({ publicKey: toPublicKeyOptions(begin.publicKey) });
        const finishResp = await fetch(`${API_BASE}/api/auth/passkey/login/finish`, {
          method: 'POST', credentials: 'include',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ challengeId: begin.challengeId, credential: credentialToJSON(cred) }),
        });
        if (!finishResp.ok) { setStatus('Passkey rejected', 'error'); return; }
        await refreshAuthState();
        setStatus('✓ Signed in with passkey', 'ok');
      } catch (e) {
        setStatus('Passkey login failed: ' + e.message, 'error');
      }
    }

    // Initial load and auto-refresh every 5 minutes
    renderVersionBadge('');
    renderDashboard();
    refreshAuthState();
    setInterval(renderDashboard, 5 * 60 * 1000);

    // ================= ADMIN CONSOLE =================
    // Behind-the-scenes GUI reachable via the settings gear (bottom right).
    // Talks to the HMAC-protected /api/admin/* endpoints.

    const adminOverlay = document.getElementById('adminOverlay');
    const adminBody = document.getElementById('adminBody');
    const adminStatus = document.getElementById('adminStatus');
    const adminVersion = document.getElementById('adminVersion');
    const adminLastUpdated = document.getElementById('adminLastUpdated');
    const openAdminBtn = document.getElementById('openAdminBtn');

    let adminData = null;
    let adminActiveTab = 'overview';
    let adminRefreshTimer = null;

    function openAdmin() {
      adminOverlay.hidden = false;
      settingsPanel.classList.remove('visible');
      loadAdminData();
      if (adminRefreshTimer) clearInterval(adminRefreshTimer);
      adminRefreshTimer = setInterval(loadAdminData, 15000);
    }

    function closeAdmin() {
      adminOverlay.hidden = true;
      if (adminRefreshTimer) {
        clearInterval(adminRefreshTimer);
        adminRefreshTimer = null;
      }
    }

    function setAdminStatus(message, kind) {
      adminStatus.textContent = message || '';
      adminStatus.className = 'admin-status' + (kind ? ' ' + kind : '');
      if (message) {
        setTimeout(() => {
          if (adminStatus.textContent === message) {
            adminStatus.textContent = '';
            adminStatus.className = 'admin-status';
          }
        }, 4000);
      }
    }

    function escapeHtml(str) {
      return String(str ?? '').replace(/[&<>"']/g, c => ({
        '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
      }[c]));
    }

    function fmtUptime(totalSeconds) {
      const s = Math.max(0, Math.floor(totalSeconds));
      const d = Math.floor(s / 86400);
      const h = Math.floor((s % 86400) / 3600);
      const m = Math.floor((s % 3600) / 60);
      if (d > 0) return `${d}d ${h}h ${m}m`;
      if (h > 0) return `${h}h ${m}m`;
      return `${m}m ${s % 60}s`;
    }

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

    function fmtClock(isoString) {
      if (!isoString) return '—';
      const date = new Date(isoString);
      if (isNaN(date)) return '—';
      return date.toLocaleString();
    }

    async function adminFetch(path, method = 'GET', body = '') {
      const resp = await fetch(`${API_BASE}${path}`, {
        method,
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: body || undefined,
      });
      if (resp.status === 401) {
        authState.authenticated = false;
        throw new Error('UNAUTHORIZED');
      }
      if (!resp.ok) {
        const text = await resp.text().catch(() => '');
        throw new Error(text.trim() || `HTTP ${resp.status}`);
      }
      return resp.json();
    }

    function adminAuthPrompt(message) {
      adminBody.innerHTML = `
        <div class="admin-auth-prompt">
          <p>${escapeHtml(message)}</p>
          <button id="adminGoSettingsBtn">Sign in via settings</button>
        </div>`;
      document.getElementById('adminGoSettingsBtn').addEventListener('click', () => {
        closeAdmin();
        settingsPanel.classList.add('visible');
        refreshAuthState();
      });
    }

    async function loadAdminData() {
      try {
        adminData = await adminFetch('/api/admin/status');
        // Don't re-render while the user is filling in the add/edit feed form
        if (!adminFeedFormState) renderAdmin();
        if (adminActiveTab === 'security') loadAdminSecurity();
        adminLastUpdated.textContent = `updated ${new Date().toLocaleTimeString()}`;
      } catch (err) {
        if (err.message === 'UNAUTHORIZED') {
          adminAuthPrompt('Your session has ended. Sign in again to continue using the admin console.');
        } else {
          setAdminStatus(`Failed to load admin data: ${err.message}`, 'error');
        }
      }
    }

    async function adminAction(path, confirmMessage, successMessage, body) {
      if (confirmMessage && !confirm(confirmMessage)) return;
      try {
        await adminFetch(path, 'POST', body !== undefined ? body : JSON.stringify({}));
        setAdminStatus(successMessage || 'Done', 'ok');
        loadAdminData();
      } catch (err) {
        if (err.message === 'UNAUTHORIZED') {
          adminAuthPrompt('Your session has ended. Sign in again to continue using the admin console.');
        } else {
          setAdminStatus(`Action failed: ${err.message}`, 'error');
        }
      }
    }

    function switchAdminTab(tab) {
      adminActiveTab = tab;
      document.querySelectorAll('.admin-tab').forEach(btn => {
        btn.classList.toggle('active', btn.getAttribute('data-tab') === tab);
      });
      renderAdmin();
      // Fetch fresh passkey/session data on tab open; renderAdmin shows the
      // cached snapshot until loadAdminSecurity re-renders with live data.
      if (tab === 'security') loadAdminSecurity();
    }

    function statCard(label, value, sub) {
      return `<div class="admin-stat-card">
        <div class="admin-stat-label">${escapeHtml(label)}</div>
        <div class="admin-stat-value">${value}</div>
        ${sub ? `<div class="admin-stat-sub">${escapeHtml(sub)}</div>` : ''}
      </div>`;
    }

    function renderOverview() {
      const d = adminData;
      const feedCount = d.feeds.length;
      const errorCount = d.feeds.filter(f => f.lastError).length;
      const itemCount = d.feeds.reduce((sum, f) => sum + (f.itemCount || 0), 0);
      const authBadge = d.server.authConfigured
        ? '<span class="admin-badge ok">configured</span>'
        : '<span class="admin-badge warn">not configured</span>';

      return `
        <div class="admin-stats-grid">
          ${statCard('Uptime', fmtUptime(d.server.uptimeSeconds), `since ${fmtClock(d.server.startTime)}`)}
          ${statCard('Version', escapeHtml(d.server.version || 'v?'), `port ${d.server.port}`)}
          ${statCard('Auth', authBadge, 'passkeys')}
          ${statCard('Feed sources', feedCount, errorCount ? `${errorCount} with errors` : 'all healthy')}
          ${statCard('Cached items', itemCount, `${d.ml.tokenCount} learned tokens`)}
          ${statCard('Click events', d.db.clickEventCount, `retention ${d.ml.retentionDays} days`)}
          ${statCard('Goroutines', d.runtime.numGoroutine, `Go ${escapeHtml(d.runtime.goVersion)}`)}
          ${statCard('CPU cores', d.runtime.numCPU, '')}
        </div>
      `;
    }

    // ================= SECURITY TAB =================

    let adminSecurityData = { passkeys: [], sessions: [] };

    async function loadAdminSecurity() {
      try {
        const [pk, sess] = await Promise.all([
          adminFetch('/api/auth/passkeys'),
          adminFetch('/api/auth/sessions'),
        ]);
        adminSecurityData.passkeys = pk.passkeys || [];
        adminSecurityData.sessions = sess.sessions || [];
      } catch (err) {
        if (err.message !== 'UNAUTHORIZED') {
          setAdminStatus(`Failed to load security data: ${err.message}`, 'error');
        }
        return;
      }
      if (adminActiveTab === 'security') adminBody.innerHTML = renderSecurity();
      wireSecurityControls();
    }

    function renderSecurity() {
      const d = adminSecurityData;
      const passkeyRows = d.passkeys.map(p => `
        <tr>
          <td>${escapeHtml(p.name || 'Passkey')}</td>
          <td>${fmtClock(p.createdAt)}</td>
          <td><button class="admin-btn-danger" data-del-passkey="${escapeHtml(p.id)}">Remove</button></td>
        </tr>`).join('');
      const sessionRows = d.sessions.map(s => `
        <tr>
          <td>${escapeHtml((s.userAgent || 'unknown').slice(0, 60))}${s.current ? ' <span class="admin-badge ok">this device</span>' : ''}</td>
          <td>${escapeHtml(s.ip || '—')}</td>
          <td>${fmtRelTime(s.lastSeen)}</td>
          <td>${fmtRelTime(s.expiresAt)}</td>
          <td><button class="admin-btn-danger" data-revoke-session="${escapeHtml(s.id)}">Revoke</button></td>
        </tr>`).join('');

      return `
        <h3 class="admin-section-title">Passkeys</h3>
        <div class="admin-passkey-enroll">
          <input type="text" id="passkeyNameInput" placeholder="Name (e.g. laptop, phone)" maxlength="64">
          <button id="enrollPasskeyBtn">&#128273; Enroll passkey</button>
        </div>
        ${d.passkeys.length ? `<table class="admin-table">
          <thead><tr><th>Name</th><th>Enrolled</th><th></th></tr></thead>
          <tbody>${passkeyRows}</tbody></table>` : '<div class="admin-empty">No passkeys enrolled yet.</div>'}
        <h3 class="admin-section-title">Active sessions</h3>
        ${d.sessions.length ? `<table class="admin-table">
          <thead><tr><th>Device</th><th>IP</th><th>Last seen</th><th>Expires</th><th></th></tr></thead>
          <tbody>${sessionRows}</tbody></table>` : '<div class="admin-empty">No active sessions.</div>'}
      `;
    }

    function wireSecurityControls() {
      const enrollBtn = document.getElementById('enrollPasskeyBtn');
      if (enrollBtn) {
        enrollBtn.addEventListener('click', async () => {
          const name = (document.getElementById('passkeyNameInput').value || '').trim();
          enrollBtn.disabled = true;
          enrollBtn.textContent = 'Waiting for authenticator...';
          try {
            const begin = await adminFetch('/api/auth/passkey/register/begin', 'POST', '{}');
            const cred = await navigator.credentials.create({ publicKey: toPublicKeyOptions(begin.publicKey) });
            await adminFetch('/api/auth/passkey/register/finish', 'POST',
              JSON.stringify({ challengeId: begin.challengeId, credential: credentialToJSON(cred), name }));
            setAdminStatus('Passkey enrolled', 'ok');
            authState.hasPasskeys = true;
            loadAdminSecurity();
          } catch (err) {
            setAdminStatus('Passkey enrollment failed: ' + err.message, 'error');
            enrollBtn.disabled = false;
            enrollBtn.textContent = '\u{1F511} Enroll passkey';
          }
        });
      }
      adminBody.querySelectorAll('[data-del-passkey]').forEach(btn => {
        btn.addEventListener('click', async () => {
          if (!confirm('Remove this passkey?')) return;
          try {
            await adminFetch('/api/auth/passkeys', 'DELETE', JSON.stringify({ id: btn.getAttribute('data-del-passkey') }));
            setAdminStatus('Passkey removed', 'ok');
            loadAdminSecurity();
          } catch (err) {
            setAdminStatus('Remove failed: ' + err.message, 'error');
          }
        });
      });
      adminBody.querySelectorAll('[data-revoke-session]').forEach(btn => {
        btn.addEventListener('click', async () => {
          if (!confirm('Revoke this session? The device will be signed out.')) return;
          try {
            await adminFetch('/api/auth/sessions', 'DELETE', JSON.stringify({ id: btn.getAttribute('data-revoke-session') }));
            setAdminStatus('Session revoked', 'ok');
            if (btn.getAttribute('data-revoke-session') === (adminSecurityData.sessions.find(s => s.current) || {}).id) {
              // we just revoked our own session
              authState.authenticated = false;
              closeAdmin();
              return;
            }
            loadAdminSecurity();
          } catch (err) {
            setAdminStatus('Revoke failed: ' + err.message, 'error');
          }
        });
      });
    }

    // Feed form state: null = hidden, {mode:'add'|'edit', ...} = visible
    let adminFeedFormState = null;

    function adminFeedFormHtml() {
      const s = adminFeedFormState;
      const categories = [...new Set(adminData.feeds.map(f => f.category))];
      const title = s.mode === 'edit' ? `Edit feed: ${s.name}` : 'Add feed';
      return `
        <form id="adminFeedFormEl" class="admin-feed-form">
          <div class="admin-feed-form-title">${escapeHtml(title)}</div>
          <input type="hidden" name="oldName" value="${escapeHtml(s.oldName || '')}">
          <div class="admin-feed-form-grid">
            <label>Category
              <input type="text" name="category" list="adminCategoryList" value="${escapeHtml(s.category || '')}" required autocomplete="off">
              <datalist id="adminCategoryList">
                ${categories.map(c => `<option value="${escapeHtml(c)}">`).join('')}
              </datalist>
            </label>
            <label>Name
              <input type="text" name="name" value="${escapeHtml(s.name || '')}" required autocomplete="off">
            </label>
            <label>Feed URL
              <input type="url" name="url" value="${escapeHtml(s.url || '')}" required autocomplete="off" placeholder="https://example.com/feed.xml">
            </label>
            <label>Site URL
              <input type="url" name="siteUrl" value="${escapeHtml(s.siteUrl || '')}" autocomplete="off" placeholder="https://example.com">
            </label>
            ${s.mode === 'add' ? `<label>Category color
              <input type="color" name="color" value="${escapeHtml(s.color || '#4ba6cd')}">
            </label>` : ''}
          </div>
          <div class="admin-feed-form-actions">
            <button type="submit" class="admin-btn">${s.mode === 'edit' ? 'Save changes' : 'Add feed'}</button>
            <button type="button" id="adminFeedFormCancelBtn" class="admin-btn">Cancel</button>
          </div>
        </form>
      `;
    }

    function renderFeeds() {
      const rows = adminData.feeds.map((f, i) => {
        let status;
        if (f.disabled) {
          status = '<span class="admin-badge paused" title="Feed is paused: not fetched and hidden from the dashboard">paused</span>';
        } else if (f.lastError) {
          status = `<span class="admin-badge error" title="${escapeHtml(f.lastError)}">error ×${f.consecutiveErrors}</span>`;
        } else {
          status = '<span class="admin-badge ok">ok</span>';
        }
        const colorDot = `<span class="admin-color-dot" style="background:${escapeHtml(f.color || '#4ba6cd')}"></span>`;
        const toggleBtn = f.disabled
          ? `<button class="admin-btn admin-btn-small" data-toggle-feed="${i}" title="Resume this feed">&#9654;</button>`
          : `<button class="admin-btn admin-btn-small" data-toggle-feed="${i}" title="Pause this feed">&#9208;</button>`;
        return `<tr class="${f.disabled ? 'admin-row-disabled' : ''}">
          <td>${colorDot}${escapeHtml(f.category)}</td>
          <td>${f.siteUrl ? `<a href="${escapeHtml(f.siteUrl)}" target="_blank" rel="noopener noreferrer">${escapeHtml(f.source)}</a>` : escapeHtml(f.source)}</td>
          <td class="admin-num">${f.itemCount}</td>
          <td title="${escapeHtml(fmtClock(f.lastFetch))}">${fmtRelTime(f.lastFetch)}</td>
          <td title="${escapeHtml(fmtClock(f.nextRefresh))}">${fmtRelTime(f.nextRefresh)}</td>
          <td class="admin-num">${f.intervalMinutes}m${f.hasETag ? ' <span class="admin-badge subtle" title="Conditional requests (ETag) active">ETag</span>' : ''}</td>
          <td>${status}</td>
          <td class="admin-row-actions">
            ${f.disabled ? '' : `<button class="admin-btn admin-btn-small" data-refresh-feed="${i}" title="Refresh this feed">&#10227;</button>`}
            ${toggleBtn}
            <button class="admin-btn admin-btn-small" data-edit-feed="${i}" title="Edit this feed">&#9998;</button>
            <button class="admin-btn admin-btn-small admin-btn-danger" data-delete-feed="${i}" title="Remove this feed">&#10005;</button>
          </td>
        </tr>`;
      }).join('');

      return `
        <div class="admin-table-toolbar">
          <button id="adminAddFeedBtn" class="admin-btn">＋ Add feed</button>
          <button id="adminRefreshAllBtn" class="admin-btn">&#10227; Refresh all feeds</button>
        </div>
        ${adminFeedFormState ? adminFeedFormHtml() : ''}
        <table class="admin-table admin-table-feeds">
          <thead><tr><th>Category</th><th>Source</th><th>Items</th><th>Last fetch</th><th>Next refresh</th><th>Interval</th><th>Status</th><th></th></tr></thead>
          <tbody>${rows}</tbody>
        </table>
      `;
    }

    function renderML() {
      const ml = adminData.ml;
      const maxWeight = ml.topTokens.length ? ml.topTokens[0].weight : 1;
      const tokenRows = ml.topTokens.map(t => {
        const pct = maxWeight > 0 ? Math.max(2, Math.round((t.weight / maxWeight) * 100)) : 0;
        return `<tr>
          <td class="admin-token">${escapeHtml(t.token)}</td>
          <td class="admin-num">${t.weight.toFixed(3)}</td>
          <td class="admin-bar-cell"><div class="admin-bar" style="width:${pct}%"></div></td>
        </tr>`;
      }).join('');

      const clickRows = adminData.db.recentClicks.map(c => `<tr>
        <td title="${escapeHtml(c.title)}">${escapeHtml(c.title.length > 60 ? c.title.slice(0, 60) + '…' : c.title)}</td>
        <td>${escapeHtml(c.source)}</td>
        <td>${escapeHtml(c.category)}</td>
        <td title="${escapeHtml(fmtClock(c.clickedAt))}">${fmtRelTime(c.clickedAt)}</td>
      </tr>`).join('');

      return `
        <div class="admin-stats-grid">
          ${statCard('Learned tokens', ml.tokenCount, `top ${ml.topTokens.length} shown`)}
          ${statCard('Click events', adminData.db.clickEventCount, `db: ${escapeHtml(ml.dbPath || 'default')}`)}
          ${statCard('Click weight', ml.clickWeight, 'per click, split across tokens')}
          ${statCard('Token decay / day', ml.tokenDecayPerDay, `max item age ${ml.maxItemAgeHours}h`)}
        </div>
        <div class="admin-prefs-row">
          <label class="admin-prefs-toggle">
            <input type="checkbox" id="clickReportingToggle" ${localStorage.getItem('dashboardClickReporting') === '1' ? 'checked' : ''}>
            Send click feedback to train ML ranking
          </label>
          <span class="admin-prefs-hint">Clicks on dashboard items are reported with your session; nothing is sent when this is off or you are signed out.</span>
        </div>
        <div class="admin-actions-row">
          <button id="adminDecayBtn" class="admin-btn">Apply decay now</button>
          <button id="adminPruneBtn" class="admin-btn">Prune old events</button>
          <button id="adminResetBtn" class="admin-btn admin-btn-danger">Reset all weights</button>
        </div>
        <h3 class="admin-section-title">Top token weights</h3>
        ${ml.topTokens.length ? `<table class="admin-table">
          <thead><tr><th>Token</th><th>Weight</th><th></th></tr></thead>
          <tbody>${tokenRows}</tbody></table>` : '<div class="admin-empty">No learned preferences yet. Click dashboard items to train the ranking.</div>'}
        <h3 class="admin-section-title">Recent clicks</h3>
        ${adminData.db.recentClicks.length ? `<table class="admin-table">
          <thead><tr><th>Title</th><th>Source</th><th>Category</th><th>When</th></tr></thead>
          <tbody>${clickRows}</tbody></table>` : '<div class="admin-empty">No click events recorded.</div>'}
      `;
    }

    function renderAdmin() {
      if (!adminData) return;
      adminVersion.textContent = adminData.server.version ? `· ${adminData.server.version}` : '';
      if (adminActiveTab === 'overview') adminBody.innerHTML = renderOverview();
      else if (adminActiveTab === 'feeds') adminBody.innerHTML = renderFeeds();
      else if (adminActiveTab === 'ml') adminBody.innerHTML = renderML();
      else adminBody.innerHTML = renderSecurity();

      // Wire up per-tab controls
      const clickToggle = document.getElementById('clickReportingToggle');
      if (clickToggle) {
        clickToggle.addEventListener('change', () => {
          localStorage.setItem('dashboardClickReporting', clickToggle.checked ? '1' : '0');
          setAdminStatus(clickToggle.checked
            ? 'Click reporting enabled — signed clicks train the ranking'
            : 'Click reporting disabled', 'ok');
        });
      }
      if (adminActiveTab === 'security') wireSecurityControls();

      const refreshAllBtn = document.getElementById('adminRefreshAllBtn');
      if (refreshAllBtn) {
        refreshAllBtn.addEventListener('click', () => adminAction('/api/admin/refresh', null, 'Feed refresh triggered'));
      }

      // Feed management controls
      const addFeedBtn = document.getElementById('adminAddFeedBtn');
      if (addFeedBtn) {
        addFeedBtn.addEventListener('click', () => {
          adminFeedFormState = { mode: 'add' };
          renderAdmin();
          const form = document.getElementById('adminFeedFormEl');
          if (form) form.querySelector('[name=category]').focus();
        });
      }
      const cancelFeedBtn = document.getElementById('adminFeedFormCancelBtn');
      if (cancelFeedBtn) {
        cancelFeedBtn.addEventListener('click', () => {
          adminFeedFormState = null;
          renderAdmin();
        });
      }
      const feedForm = document.getElementById('adminFeedFormEl');
      if (feedForm) {
        feedForm.addEventListener('submit', async (e) => {
          e.preventDefault();
          const fd = new FormData(feedForm);
          const payload = {
            category: String(fd.get('category') || '').trim(),
            name: String(fd.get('name') || '').trim(),
            url: String(fd.get('url') || '').trim(),
            siteUrl: String(fd.get('siteUrl') || '').trim(),
            oldName: String(fd.get('oldName') || '').trim(),
            color: String(fd.get('color') || '').trim(),
          };
          if (!payload.category || !payload.name || !payload.url) {
            setAdminStatus('Category, name and feed URL are required', 'error');
            return;
          }
          const isEdit = payload.oldName !== '';
          const formState = adminFeedFormState;
          adminFeedFormState = null;
          try {
            await adminFetch('/api/admin/feeds/save', 'POST', JSON.stringify(payload));
            setAdminStatus(isEdit ? 'Feed updated' : 'Feed added — fetching now...', 'ok');
            loadAdminData();
            renderDashboard();
          } catch (err) {
            adminFeedFormState = formState; // keep the form open with user input
            renderAdmin();
            if (form) {
              for (const [key, value] of Object.entries(payload)) {
                const input = feedForm.querySelector(`[name=${key}]`);
                if (input) input.value = value;
              }
            }
            if (err.message === 'UNAUTHORIZED') {
              adminAuthPrompt('Your session has ended. Sign in again to continue using the admin console.');
            } else {
              setAdminStatus(err.message, 'error');
            }
          }
        });
      }
      adminBody.querySelectorAll('[data-edit-feed]').forEach(btn => {
        btn.addEventListener('click', () => {
          const feed = adminData.feeds[parseInt(btn.getAttribute('data-edit-feed'), 10)];
          if (!feed) return;
          adminFeedFormState = {
            mode: 'edit',
            category: feed.category,
            name: feed.source,
            oldName: feed.source,
            url: feed.url,
            siteUrl: feed.siteUrl,
            color: feed.color,
          };
          renderAdmin();
          const form = document.getElementById('adminFeedFormEl');
          if (form) form.querySelector('[name=url]').focus();
        });
      });
      adminBody.querySelectorAll('[data-toggle-feed]').forEach(btn => {
        btn.addEventListener('click', () => {
          const feed = adminData.feeds[parseInt(btn.getAttribute('data-toggle-feed'), 10)];
          if (!feed) return;
          const pauseMode = !feed.disabled;
          adminAction(
            '/api/admin/feeds/toggle',
            null,
            pauseMode ? `Feed "${feed.source}" paused` : `Feed "${feed.source}" resumed — fetching now...`,
            JSON.stringify({ category: feed.category, name: feed.source, disabled: pauseMode })
          ).then(() => renderDashboard());
        });
      });
      adminBody.querySelectorAll('[data-delete-feed]').forEach(btn => {
        btn.addEventListener('click', () => {
          const feed = adminData.feeds[parseInt(btn.getAttribute('data-delete-feed'), 10)];
          if (!feed) return;
          adminAction(
            '/api/admin/feeds/delete',
            `Remove feed "${feed.source}" from category "${feed.category}"? The config file will be updated.`,
            'Feed removed',
            JSON.stringify({ category: feed.category, name: feed.source })
          ).then(() => renderDashboard());
        });
      });
      adminBody.querySelectorAll('[data-refresh-feed]').forEach(btn => {
        btn.addEventListener('click', () => {
          const feed = adminData.feeds[parseInt(btn.getAttribute('data-refresh-feed'), 10)];
          if (feed) {
            adminAction('/api/admin/refresh', null, `Refreshing ${feed.source}...`);
          }
        });
      });
      const decayBtn = document.getElementById('adminDecayBtn');
      if (decayBtn) decayBtn.addEventListener('click', () => adminAction('/api/admin/ml/decay', null, 'Token decay applied'));
      const pruneBtn = document.getElementById('adminPruneBtn');
      if (pruneBtn) pruneBtn.addEventListener('click', () => adminAction('/api/admin/ml/prune', 'Prune click events older than the retention window?', 'Old events pruned'));
      const resetBtn = document.getElementById('adminResetBtn');
      if (resetBtn) resetBtn.addEventListener('click', () => adminAction('/api/admin/ml/reset', 'Reset ALL learned token weights? This cannot be undone.', 'Token weights reset'));
    }

    // Wire up admin console controls
    openAdminBtn.addEventListener('click', openAdmin);
    document.getElementById('adminCloseBtn').addEventListener('click', closeAdmin);
    document.getElementById('adminRefreshBtn').addEventListener('click', loadAdminData);
    adminOverlay.addEventListener('click', (e) => {
      if (e.target === adminOverlay) closeAdmin();
    });
    document.querySelectorAll('.admin-tab').forEach(btn => {
      btn.addEventListener('click', () => switchAdminTab(btn.getAttribute('data-tab')));
    });