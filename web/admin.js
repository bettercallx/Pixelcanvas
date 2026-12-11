// admin login page: POST /api/login, then back to the canvas, where History shows up for the admin

const msg = document.getElementById("admin-msg");
const form = document.getElementById("login-form");
const submit = document.getElementById("login-submit");
const loggedIn = document.getElementById("logged-in");

function show(state, text, isError = false) {
  msg.textContent = text;
  msg.classList.toggle("error", isError);
  form.hidden = state !== "form";
  loggedIn.hidden = state !== "in";
}

async function check() {
  try {
    const res = await fetch("/api/me", { cache: "no-store" });
    const me = await res.json();
    if (!me.configured) show("none", "Admin login isn't set up on this server (ADMIN_PASSWORD_HASH is empty).");
    else if (me.admin) show("in", "You are logged in as admin.");
    else show("form", "");
  } catch (err) {
    show("none", "Could not reach the server: " + err.message, true);
  }
}

form.addEventListener("submit", async (e) => {
  e.preventDefault();
  submit.disabled = true;
  msg.textContent = "";
  msg.classList.remove("error");
  try {
    const res = await fetch("/api/login", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        username: document.getElementById("login-user").value,
        password: document.getElementById("login-pass").value,
      }),
    });
    if (res.ok) {
      location.href = "/";
      return;
    }
    const body = await res.json().catch(() => ({}));
    msg.textContent = body.error || `Login failed (HTTP ${res.status})`;
    msg.classList.add("error");
    document.getElementById("login-pass").value = "";
  } catch (err) {
    msg.textContent = "Could not reach the server: " + err.message;
    msg.classList.add("error");
  } finally {
    submit.disabled = false;
  }
});

document.getElementById("login-logout").addEventListener("click", async () => {
  await fetch("/api/logout", { method: "POST" }).catch(() => {});
  check();
});

check();
