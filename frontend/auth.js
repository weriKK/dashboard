(function () {
  'use strict';

  window.Dashboard = window.Dashboard || {};
  const D = window.Dashboard;

  // auth.js loads first (index.html), so it owns the API base; scripts.js
  // and admin.js consume it from the namespace.
  const API_BASE = window.location.origin;
  D.API_BASE = API_BASE;

  const STATUS_TIMEOUT_MS = 3000;
  const STATUS_ERROR_COLOR = '#ff6b6b';
  const STATUS_OK_COLOR = '#9ee7ff';

  // Single source of truth for auth state (shared with admin.js via namespace)
  const authState = {
    authenticated: false,
    hasPasskeys: false,
    // Set when /api/auth/session could not be reached; the last known
    // authenticated/hasPasskeys values are kept so a transport blip never
    // silently signs the user out of the UI.
    loadError: false,
  };
  D.authState = authState;

  // Settings panel
  const settingsGear = document.getElementById('settingsGear');
  const settingsPanel = document.getElementById('settingsPanel');
  const settingsClose = document.getElementById('closeBtnSettings');
  const settingsStatus = document.getElementById('settingsStatus');
  D.settingsPanel = settingsPanel;

  // Visibility is class-driven: styles.css keeps #settingsPanel at
  // display:none and shows it via .visible (the hidden attribute is
  // overridden by the author display rule).
  settingsGear.addEventListener('click', () => {
    settingsPanel.classList.toggle('visible');
    if (settingsPanel.classList.contains('visible')) refreshAuthState();
  });

  settingsClose.addEventListener('click', () => {
    settingsPanel.classList.remove('visible');
  });

  // Render auth UI
  function renderAuthUi() {
    const authLoggedOut = document.getElementById('authLoggedOut');
    const authLoggedIn = document.getElementById('authLoggedIn');
    const passkeyLoginBtn = document.getElementById('passkeyLoginBtn');

    // State is conveyed by the two blocks and the passkey button's hidden
    // flag; there is no separate status element in the markup.
    authLoggedOut.hidden = authState.authenticated;
    authLoggedIn.hidden = !authState.authenticated;
    passkeyLoginBtn.hidden = !authState.hasPasskeys;

    // Keep the open admin console in sync with the session (hook registered
    // by admin.js; no direct reference to admin.js internals here).
    if (authState.authenticated && D.syncAdminConsole) {
      D.syncAdminConsole();
    }
  }

  function setSettingsStatus(text, kind) {
    settingsStatus.textContent = text;
    settingsStatus.style.color = kind === 'error' ? STATUS_ERROR_COLOR : STATUS_OK_COLOR;
    if (text) setTimeout(() => { settingsStatus.textContent = ''; }, STATUS_TIMEOUT_MS);
  }

  // Refresh auth state from the server
  async function refreshAuthState() {
    try {
      const resp = await fetch(`${API_BASE}/api/auth/session`, { credentials: 'include' });
      const data = await resp.json();
      authState.authenticated = !!data.authenticated;
      authState.hasPasskeys = !!data.hasPasskeys;
      authState.loadError = false;
    } catch (e) {
      // Transport failure only: keep the last known state and flag the error
      // instead of flipping to signed-out on a network blip.
      authState.loadError = true;
      console.warn('Auth state refresh failed; keeping prior state', e);
      return;
    }
    renderAuthUi();
  }
  D.refreshAuthState = refreshAuthState;

  // Logout
  async function logout() {
    try {
      await fetch(`${API_BASE}/api/auth/logout`, { method: 'POST', credentials: 'include' });
    } catch {
      // ignore network errors on logout
    }
    if (D.onSignedOut) D.onSignedOut();
    await refreshAuthState();
    setSettingsStatus('Signed out', 'ok');
  }

  document.getElementById('logoutBtn').addEventListener('click', logout);

  // Base64url helpers for WebAuthn
  function b64urlToBuffer(b64url) {
    const pad = '='.repeat((4 - b64url.length % 4) % 4);
    const base64 = (b64url + pad).replace(/-/g, '+').replace(/_/g, '/');
    const raw = atob(base64);
    const buf = new Uint8Array(raw.length);
    for (let i = 0; i < raw.length; i++) buf[i] = raw.charCodeAt(i);
    return buf;
  }

  function bufferToB64url(buf) {
    const bytes = new Uint8Array(buf);
    let str = '';
    for (let i = 0; i < bytes.length; i++) str += String.fromCharCode(bytes[i]);
    return btoa(str).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  }

  function toPublicKeyOptions(opts) {
    return {
      ...opts,
      challenge: b64urlToBuffer(opts.challenge),
      user: opts.user ? {
        ...opts.user,
        id: b64urlToBuffer(opts.user.id),
      } : undefined,
      excludeCredentials: opts.excludeCredentials
        ? opts.excludeCredentials.map(c => ({ ...c, id: b64urlToBuffer(c.id) }))
        : undefined,
    };
  }
  D.toPublicKeyOptions = toPublicKeyOptions;

  function credentialToJSON(cred) {
    return {
      id: bufferToB64url(cred.id),
      rawId: bufferToB64url(cred.rawId),
      type: cred.type,
      response: {
        clientDataJSON: bufferToB64url(cred.response.clientDataJSON),
        attestationObject: bufferToB64url(cred.response.attestationObject),
        authenticatorData: bufferToB64url(cred.response.authenticatorData),
        userHandle: cred.response.userHandle ? bufferToB64url(cred.response.userHandle) : undefined,
      },
    };
  }
  D.credentialToJSON = credentialToJSON;

  // Passkey login
  async function passkeyLogin() {
    setSettingsStatus('Signing in...', 'ok');
    try {
      const optsResp = await fetch(`${API_BASE}/api/auth/passkey/login/options`, {
        method: 'POST',
        credentials: 'include',
      });
      const opts = await optsResp.json();
      const cred = await navigator.credentials.get({
        publicKey: toPublicKeyOptions(opts.publicKey),
      });
      const body = credentialToJSON(cred);
      const verifyResp = await fetch(`${API_BASE}/api/auth/passkey/login`, {
        method: 'POST',
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      if (!verifyResp.ok) throw new Error('Verification failed');
      await refreshAuthState();
      setSettingsStatus('Signed in with passkey', 'ok');
    } catch (e) {
      setSettingsStatus('Sign-in failed: ' + e.message, 'error');
    }
  }

  document.getElementById('passkeyLoginBtn').addEventListener('click', passkeyLogin);

  // Initial auth state load
  refreshAuthState();
})();