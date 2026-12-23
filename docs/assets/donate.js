// Copy buttons. The addresses themselves live in the page and are never built here.
document.querySelectorAll(".address").forEach((block) => {
  const code = block.querySelector("code");
  const coin = block.closest("li").querySelector("h2").firstChild.data.trim();
  const button = document.createElement("button");
  button.type = "button";
  button.textContent = "Copy address";
  button.setAttribute("aria-label", `Copy address: ${coin}`);
  button.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(code.textContent);
      button.textContent = "Copied";
    } catch {
      getSelection().selectAllChildren(code);
      button.textContent = "Selected";
    }
    setTimeout(() => { button.textContent = "Copy address"; }, 2000);
  });
  block.append(button);
});
