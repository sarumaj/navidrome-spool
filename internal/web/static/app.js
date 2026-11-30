// navidrome-spool's little script: what works without it works with it too, only quicker.
document.documentElement.classList.add("js");

// The Keep switches save at once: the form is sent when one is flipped.
document.querySelectorAll("form[data-autosave]").forEach((form) => {
  form.addEventListener("change", (event) => {
    if (!event.target.matches("input[type=checkbox]")) return;
    const note = form.querySelector(".saving-note");
    if (note) note.textContent = "Saving…";
    form.requestSubmit();
  });
});

// Buttons that undo something ask first.
document.querySelectorAll("[data-confirm]").forEach((el) => {
  el.addEventListener("click", (event) => {
    if (!window.confirm(el.dataset.confirm)) event.preventDefault();
  });
});
