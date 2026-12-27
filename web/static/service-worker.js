self.addEventListener('push', event => {
  event.waitUntil((async () => {
    let notice;
    try { notice = event.data?.json().notification; } catch (_) {}
    const navigate = sameSite(notice?.navigate);
    await self.registration.showNotification(notice?.title || 'Fab needs you', {
      body: notice?.body || 'Open Fab to review waiting decisions.',
      icon: '/static/fab-192.png',
      tag: notice?.title === 'Fab test' ? 'fab-test' : 'fab-attention',
      data: { navigate },
    });
    const count = Number(notice?.app_badge);
    if (Number.isSafeInteger(count) && count >= 0) {
      try { await self.navigator.setAppBadge?.(count); } catch (_) {}
    }
  })());
});

self.addEventListener('notificationclick', event => {
  event.notification.close();
  const navigate = sameSite(event.notification.data?.navigate);
  event.waitUntil((async () => {
    const existing = (await self.clients.matchAll({ type: 'window', includeUncontrolled: true }))[0];
    if (existing) {
      try {
        const opened = await existing.navigate(navigate);
        if (opened) return opened.focus();
      } catch (_) {}
    }
    return self.clients.openWindow(navigate);
  })());
});

function sameSite(target) {
  if (target) {
    try {
      const url = new URL(target, self.location.origin);
      if (url.origin === self.location.origin) return url.href;
    } catch (_) {}
  }
  return new URL('/#needs-you', self.location.origin).href;
}
