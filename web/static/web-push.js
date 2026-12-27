const endpoint = '/v1/web-push';

async function getManager(install) {
  if (navigator.standalone === false) return null;
  if (window.pushManager) return window.pushManager;
  if (!('PushManager' in window) || !navigator.serviceWorker) return null;
  if (install) {
    await navigator.serviceWorker.register('/service-worker.js');
    return (await navigator.serviceWorker.ready).pushManager;
  }
  return (await navigator.serviceWorker.getRegistration('/'))?.pushManager;
}

async function send(action, subscription) {
  const response = await fetch(`${endpoint}/${action}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(subscription),
  });
  if (!response.ok) {
    const result = await response.json().catch(() => ({}));
    throw new Error(result.error || 'Fab could not update web push.');
  }
}

let badgeTimer;
export function refreshPushBadge() {
  if (!navigator.setAppBadge || window.Notification?.permission !== 'granted') return;
  clearTimeout(badgeTimer);
  badgeTimer = setTimeout(async () => {
    try {
      const manager = await getManager(false);
      if (!await manager?.getSubscription()) return;
      const response = await fetch('/v1/needs');
      if (!response.ok) return;
      const { needs, otherQuestions } = await response.json();
      await navigator.setAppBadge(needs.length + otherQuestions.length);
    } catch (_) {
      // The last known badge is useful while the tailnet is reconnecting.
    }
  }, 200);
}

class FabWebPush extends HTMLElement {
  async connectedCallback() {
    if (this.firstChild) return;
    let response;
    try { response = await fetch(endpoint); } catch (_) { return; }
    if (!response.ok) return;
    const { publicKey } = await response.json().catch(() => ({}));
    if (!publicKey || !this.isConnected) return;
    this.className = 'section fab-push-settings';
    this.innerHTML = `
      <h2 class="section-title">Notifications</h2>
      <div class="row">
        <button type="button" class="btn btn-sm" data-toggle disabled>Enable notifications</button>
        <button type="button" class="btn btn-sm" data-test disabled>Send test notification</button>
      </div>
      <div class="hint" role="status"></div>`;
    const toggle = this.querySelector('[data-toggle]');
    const test = this.querySelector('[data-test]');
    const status = this.querySelector('[role=status]');
    const sync = () => {
      toggle.disabled = !manager;
      test.disabled = !subscription;
      toggle.textContent = subscription ? 'Turn off notifications' : 'Enable notifications';
    };
    let manager, subscription;
    try {
      manager = await getManager(true);
      subscription = await manager?.getSubscription();
    } catch (_) {}
    status.textContent = manager
      ? 'Fab alerts you when work needs your attention.'
      : 'On iPhone, add Fab to your Home Screen and open it as a web app to enable notifications.';
    sync();
    const run = async action => {
      toggle.disabled = test.disabled = true;
      try { await action(); } catch (err) {
        status.textContent = window.Notification?.permission === 'denied'
          ? 'Allow Fab notifications in your device settings, then try again.'
          : err.message;
      } finally { sync(); }
    };
    toggle.onclick = () => run(async () => {
      if (subscription) {
        await send('unsubscribe', { endpoint: subscription.endpoint });
        await subscription.unsubscribe();
        subscription = null;
        await navigator.clearAppBadge?.();
        status.textContent = 'Notifications are off on this device.';
        return;
      }
      // Subscribe directly in the click handler so iOS can ask permission.
      const key = Uint8Array.from(atob(publicKey.replace(/-/g, '+').replace(/_/g, '/')), c => c.charCodeAt(0));
      const current = await manager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
      await send('subscribe', current.toJSON());
      subscription = current;
      status.textContent = 'Notifications are on for this device.';
      refreshPushBadge();
    });
    test.onclick = () => run(async () => {
      await send('test', { endpoint: subscription.endpoint });
      status.textContent = 'Push service accepted the test notification.';
    });
  }
}

customElements.define('fab-web-push', FabWebPush);
