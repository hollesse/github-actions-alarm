// Shows the numbers of the day under the pointer or finger.
for (const chart of document.querySelectorAll('.chart')) {
  const readout = chart.querySelector('.chart-readout');
  const latest = readout.textContent;
  const plot = chart.querySelector('.chart-plot');
  let active;
  const show = (day) => {
    active?.classList.remove('active');
    active = day;
    active?.classList.add('active');
    readout.textContent = day ? day.dataset.text : latest;
  };
  plot.addEventListener('pointermove', (e) => show(document.elementFromPoint(e.clientX, e.clientY)?.closest('.chart-day')));
  plot.addEventListener('pointerdown', (e) => show(e.target.closest('.chart-day')));
  plot.addEventListener('pointerleave', (e) => { if (e.pointerType === 'mouse') show(); });
}
