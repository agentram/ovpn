// The Desk window loads only when asked: it is the largest part of this page.
(() => {
  const start = document.querySelector(".window-start");
  start.hidden = false;
  start.addEventListener("click", () => {
    const frame = document.createElement("iframe");
    frame.src = "desk/";
    frame.title = "OVPN Desk with sample data";
    start.textContent = "Starting…";
    frame.addEventListener("load", () => {
      start.previousElementSibling.remove();
      start.remove();
      document.getElementById("desk-window").classList.add("is-live");
      frame.focus();
    }, { once: true });
    start.parentElement.append(frame);
  });
})();
