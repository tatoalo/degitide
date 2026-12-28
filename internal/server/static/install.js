"use strict";

if ("serviceWorker" in navigator && window.isSecureContext) {
  navigator.serviceWorker.register("/sw.js").catch((error) => {
    console.warn("Degitide offline page unavailable", error);
  });
}

const installButton = document.getElementById("installButton");
if (installButton && window.isSecureContext &&
    !matchMedia("(display-mode: standalone)").matches && !navigator.standalone) {
  let promptEvent;
  const appleMobile = /iPad|iPhone|iPod/.test(navigator.userAgent) ||
    (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
  if (appleMobile) installButton.hidden = false;
  window.addEventListener("beforeinstallprompt", (event) => {
    event.preventDefault();
    promptEvent = event;
    installButton.hidden = false;
  });
  installButton.addEventListener("click", () => {
    if (!promptEvent) {
      document.getElementById("installDialog").showModal();
      return;
    }
    promptEvent.prompt();
    promptEvent = null;
    installButton.hidden = true;
  });
  window.addEventListener("appinstalled", () => {
    promptEvent = null;
    installButton.hidden = true;
  });
}
