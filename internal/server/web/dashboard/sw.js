// camhub's service worker: it only shows notifications. It caches nothing and serves nothing.
"use strict";

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

self.addEventListener("push", (e) => {
  let d = {};
  try { d = e.data.json(); } catch { /* still show something: browsers require it */ }
  e.waitUntil(self.registration.showNotification(d.title || "camhub", {
    body: d.body || "",
    tag: d.tag || "camhub",
    renotify: !!d.alert, // "not watching" sounds again; "watching again" replaces it quietly
    icon: "/icon-192.png",
    data: { url: d.url || "/cameras" },
    ...(d.image ? { image: d.image } : {}), // a photo with the alert, where the browser shows one
  }));
});

self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  const url = (e.notification.data && e.notification.data.url) || "/cameras";
  e.waitUntil((async () => {
    const open = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
    const dashboard = open.find((c) => !new URL(c.url).pathname.startsWith("/mesh-camera-node/"));
    if (!dashboard) return self.clients.openWindow(url);
    await dashboard.focus();
    if (url !== "/cameras" && dashboard.navigate) await dashboard.navigate(url).catch(() => {});
  })());
});
