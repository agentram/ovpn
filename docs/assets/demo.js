// The Desk window loads only when asked: it is the largest part of this page.
(() => {
  const start = document.querySelector(".window-start");
  start.hidden = false;
  start.addEventListener("click", () => {
    const frame = document.createElement("iframe");
    frame.src = "desk/?theme=dark&lang=en";
    frame.title = "OVPN Desk with sample data";
    start.textContent = "Starting…";
    frame.addEventListener("load", () => {
      start.previousElementSibling.remove();
      start.remove();
      document.getElementById("desk-window").classList.add("is-live");
      frame.focus();
    }, { once: true });
    start.parentElement.append(frame);
    // The app is laid out for a computer window: on a smaller one the whole picture shrinks.
    new ResizeObserver(([{ contentRect: { width, height } }]) => {
      const scale = Math.min(1, width / 1100);
      frame.style.width = `${width / scale}px`;
      frame.style.height = `${height / scale}px`;
      frame.style.transform = `scale(${scale})`;
    }).observe(start.parentElement);
  });
})();
