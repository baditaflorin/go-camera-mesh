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
  }));
});

self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  e.waitUntil((async () => {
    const open = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
    const dashboard = open.find((c) => !new URL(c.url).pathname.startsWith("/mesh-camera-node/"));
    return dashboard ? dashboard.focus() : self.clients.openWindow("/cameras");
  })());
});
