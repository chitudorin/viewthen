(function () {
  try {
    if (window.innerWidth > 640 && window.localStorage.getItem('vt_guide_open') === '1') {
      document.body.classList.add('guide-open', 'guide-restoring');
    }
  } catch (err) {
    // Ignore storage access errors in restricted browsing contexts.
  }
})();
