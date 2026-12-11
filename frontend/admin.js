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
        if (adminActiveTab === 'metrics') loadAdminMetrics();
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
      if (tab === 'metrics') loadAdminMetrics();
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
            <label>Refresh interval (minutes)
              <input type="number" name="intervalMinutes" min="1" max="1440" step="1" value="${escapeHtml(s.intervalMinutes || '')}" autocomplete="off" placeholder="global default">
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
          <td class="admin-num">${f.intervalMinutes}m${f.intervalOverride ? ' <span class="admin-badge subtle" title="Per-source interval override configured">override</span>' : ''}${f.hasETag ? ' <span class="admin-badge subtle" title="Conditional requests (ETag) active">ETag</span>' : ''}</td>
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

    // ================= METRICS TAB =================

    let adminMetricsData = null;

    async function loadAdminMetrics() {
      try {
        adminMetricsData = await adminFetch('/api/admin/metrics');
      } catch (err) {
        if (err.message !== 'UNAUTHORIZED') {
          setAdminStatus(`Failed to load metrics: ${err.message}`, 'error');
        }
        return;
      }
      if (adminActiveTab === 'metrics') adminBody.innerHTML = renderMetrics();
    }

    function fmtMillis(ms) {
      if (!ms) return '—';
      return ms >= 1000 ? `${(ms / 1000).toFixed(2)}s` : `${ms.toFixed(1)}ms`;
    }

    function renderMetrics() {
      const m = adminMetricsData;
      if (!m) return '<div class="admin-loading">Loading metrics...</div>';

      const totalRequests = m.routes.reduce((s, r) => s + r.count, 0);
      const totalErrors = m.routes.reduce((s, r) => s + r.errors, 0);
      const routes = [...m.routes].sort((a, b) => b.count - a.count);
      const routeRows = routes.map(r => `<tr>
        <td class="admin-token">${escapeHtml(r.route)}</td>
        <td class="admin-num">${r.count}</td>
        <td class="admin-num">${r.errors || '—'}</td>
        <td class="admin-num">${fmtMillis(r.avgMillis)}</td>
        <td class="admin-num">${fmtMillis(r.maxMillis)}</td>
      </tr>`).join('');

      return `
        <div class="admin-stats-grid">
          ${statCard('Requests served', totalRequests, `${totalErrors} server errors`)}
          ${statCard('Rate-limit hits', m.rateLimited, 'requests rejected (429)')}
          ${statCard('Feed fetches', m.feeds.fetches, `${m.feeds.errors} failed`)}
          ${statCard('Items parsed', m.feeds.itemsParsed, `avg ${m.feeds.avgItemsPerOk} per successful fetch`)}
          ${statCard('Clicks recorded', m.clicks.recorded, `${m.clicks.ignored} unsigned ignored`)}
          ${statCard('Uptime', fmtUptime(m.uptimeSeconds), 'since process start')}
        </div>
        <p class="admin-prefs-hint">Counters are process-local and reset on restart. Request logs go to the container logs (one line per request; health probes excluded).</p>
        <h3 class="admin-section-title">Per-route latency</h3>
        ${routes.length ? `<table class="admin-table">
          <thead><tr><th>Route</th><th>Requests</th><th>5xx</th><th>Avg</th><th>Max</th></tr></thead>
          <tbody>${routeRows}</tbody></table>` : '<div class="admin-empty">No requests recorded yet.</div>'}
        <div class="admin-actions-row">
          <button id="adminMetricsRefreshBtn" class="admin-btn">&#10227; Reload metrics</button>
        </div>
      `;
    }

    function renderAdmin() {
      if (!adminData) return;
      adminVersion.textContent = adminData.server.version ? `· ${adminData.server.version}` : '';
      if (adminActiveTab === 'overview') adminBody.innerHTML = renderOverview();
      else if (adminActiveTab === 'feeds') adminBody.innerHTML = renderFeeds();
      else if (adminActiveTab === 'ml') adminBody.innerHTML = renderML();
      else if (adminActiveTab === 'metrics') adminBody.innerHTML = renderMetrics();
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

      const metricsRefreshBtn = document.getElementById('adminMetricsRefreshBtn');
      if (metricsRefreshBtn) metricsRefreshBtn.addEventListener('click', loadAdminMetrics);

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
            intervalMinutes: parseInt(fd.get('intervalMinutes'), 10) || 0,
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
                if (input) input.value = (key === 'intervalMinutes' && !value) ? '' : value;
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
            intervalMinutes: feed.intervalOverride || '',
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

    // Initial auth state; the dashboard boot lives in scripts.js so a
    // failure in this admin wiring can't leave the page stuck loading.
    renderVersionBadge('');
    refreshAuthState();
