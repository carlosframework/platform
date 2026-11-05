window.violations = [];
document.addEventListener('securitypolicyviolation', e => window.violations.push(e.effectiveDirective));
document.cookie = 'shop_script=1; Path=/; Secure; SameSite=Lax';
window.externalRan = true;
fetch(new URL('/api/shop', location.href)).then(r => r.json()).then(data => {
  document.querySelector('#fetched').textContent = data.shop ? 'shop' : '';
  window.demoReady = true;
});
window.hostile = async function (foreign) {
  document.querySelector('#carlos-demo-warning').remove();
  const image = new Image();
  image.src = foreign + '/image';
  document.body.append(image);
  const script = document.createElement('script');
  script.src = foreign + '/script';
  document.body.append(script);
  document.querySelector('#foreign-form').submit();
  try { await fetch(foreign + '/fetch'); } catch (_) { window.foreignFetchBlocked = true; }
};
