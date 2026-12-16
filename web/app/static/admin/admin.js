// Forever Admin: opens and closes the page's dialogs. Everything else is plain forms.
document.addEventListener('click', (event) => {
  const open = event.target.closest('[data-open]');
  if (open) document.getElementById(open.dataset.open).showModal();
  const close = event.target.closest('[data-close]');
  if (close) close.closest('dialog').close();
  if (event.target.tagName === 'DIALOG') event.target.close(); // a click outside it
});
