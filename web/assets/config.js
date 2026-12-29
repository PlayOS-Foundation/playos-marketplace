/* PlayOS Store portal runtime configuration.
 * PLAYOS_AUTH_ORIGIN is the public PlayOSUniverse identity origin (auth.playos.dev).
 * PLAYOS_CATALOG_URL is the same-origin signed catalog endpoint; a standalone
 * preview can override it with ?catalog=catalog.json.
 */
window.PLAYOS_AUTH_ORIGIN = "https://auth.playos.dev";
window.PLAYOS_SIGNIN_URL = "https://playos.dev/signin.html";
window.PLAYOS_SIGNUP_URL = "https://playos.dev/signup.html";
window.PLAYOS_CATALOG_URL = "/api/v1/marketplace/catalog.json";
