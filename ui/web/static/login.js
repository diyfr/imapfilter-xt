// Page de connexion (mode MAILFILTER_UI_AUTH=password). Ce script ne dépend que de lib.js (icônes).
import { icon } from './lib.js';

document.getElementById('logo').append(icon('logo', 20));

// Une redirection 302 conserve le fragment : on le garde pour revenir à la page demandée.
if (location.hash.length > 1) sessionStorage.setItem('ifxt-hash', location.hash);

const form = document.getElementById('login');
const err = document.getElementById('err');
const button = form.querySelector('button');

function fail(message) {
  err.textContent = message;
  err.hidden = false;
}

form.addEventListener('submit', async (e) => {
  e.preventDefault();
  err.hidden = true;
  const { login, password } = form.elements;
  if (!login.value || !password.value) {
    fail('Saisissez votre identifiant et votre mot de passe.');
    return;
  }
  button.disabled = true;
  try {
    const resp = await fetch('/auth/login', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'mailfilter-ui' },
      body: JSON.stringify({ login: login.value, password: password.value }),
    });
    if (resp.ok) {
      location.replace('/');
      return;
    }
    let message = 'Connexion impossible.';
    try { message = (await resp.json()).error || message; } catch { /* corps non JSON */ }
    fail(message);
    password.value = '';
    password.focus();
  } catch {
    fail('Le serveur est injoignable.');
  } finally {
    button.disabled = false;
  }
});
