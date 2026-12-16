// Forever Admin: opens and closes the page's dialogs, and tells them who they are about. Everything else is plain forms.
let about = {};
document.addEventListener('click', (event) => {
  const open = event.target.closest('[data-open]');
  const close = event.target.closest('[data-close]');
  if (open) {
    const { open: id, ...data } = open.dataset;
    const from = open.closest('dialog');
    // a dialog's own button (Kick in the player's) keeps what that dialog was about
    if (from) from.close();
    else about = data;
    const dialog = document.getElementById(id);
    for (const spot of dialog.querySelectorAll('[data-show]')) spot.textContent = about[spot.dataset.show] || '';
    for (const field of dialog.querySelectorAll('[data-fill]')) field.value = about[field.dataset.fill] || '';
    dialog.showModal();
  } else if (close) {
    close.closest('dialog').close();
  } else if (event.target.tagName === 'DIALOG') {
    // the dialog itself is only hit outside its content: its backdrop, or its padding
    const box = event.target.getBoundingClientRect();
    if (event.clientX < box.left || event.clientX > box.right || event.clientY < box.top || event.clientY > box.bottom) event.target.close();
  }
});
