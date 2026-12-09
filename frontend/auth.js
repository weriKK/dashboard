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
