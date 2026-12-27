"""Exercise both production bundles against in-memory API and widget fixtures."""

import re
from pathlib import Path
from urllib.parse import parse_qs, urlparse

from playwright.sync_api import expect, sync_playwright


ORIGIN = "https://account.example.test"
EMAIL = "member+tag@example.test"
WIDGET = """
window.turnstile = {
  ready(fn) { fn() },
  render(element, options) {
    window.challenge = options
    window.widgets = (window.widgets || 0) + 1
    return String(window.widgets)
  },
  remove() {}, reset() {}, execute() {}, getResponse() { return '' }
}
const loaded = new URL(document.currentScript.src).searchParams.get('onload')
if (loaded) window[loaded]()
"""


def exercise(browser, theme):
    root = Path('web', theme, 'dist').resolve()
    page = browser.new_page(locale='en-US')
    page.set_default_timeout(10000)
    errors = []
    page.on('pageerror', lambda error: errors.append('pageerror: ' + str(error)))
    page.on('response', lambda response: errors.append('HTTP ' + str(response.status) + ' ' + response.url) if response.status >= 400 else None)
    status = dict(setup=True, register_enabled=True, password_register_enabled=True,
                  password_login_enabled=True, email_verification=True,
                  turnstile_check=True, turnstile_site_key='fixture')
    requests = []

    def intercept(route):
        req = route.request
        url = urlparse(req.url)
        if url.hostname == 'challenges.cloudflare.com':
            return route.fulfill(content_type='application/javascript', body=WIDGET)
        if url.hostname != 'account.example.test':
            return route.abort()
        if url.path.startswith('/api/'):
            data = {'status': True} if url.path == '/api/setup' else {}
            if url.path == '/api/status':
                data = status
            if url.path in ['/api/verification', '/api/user/register', '/api/user/login', '/api/reset_password']:
                requests.append((url.path, parse_qs(url.query), req.post_data_json if req.post_data else {}))
                return route.fulfill(json={'success': url.path == '/api/verification', 'message': 'fixture'})
            return route.fulfill(json={'success': True, 'data': data})
        asset = (root / url.path.lstrip('/')).resolve()
        if req.resource_type == 'document':
            asset = root / 'index.html'
        if not asset.is_relative_to(root) or not asset.is_file():
            return route.abort()
        return route.fulfill(path=asset)

    page.route('**/*', intercept)
    classic = theme == 'classic'
    signup = '/register' if classic else '/sign-up'
    login = '/login' if classic else '/sign-in'
    reset = '/reset' if classic else '/forgot-password'
    submit = page.locator('form button[type=submit]').last

    def visit(path):
        page.goto(ORIGIN + path)
        if path == signup and not (status['register_enabled'] and status['password_register_enabled']):
            page.locator('p[role=status]').first.wait_for()
            return
        page.locator('form input').first.wait_for()
        if status['turnstile_check']:
            page.wait_for_function('!!window.challenge')

    def send(button, path, token):
        previous = page.evaluate('window.widgets')
        if token:
            page.evaluate('(value) => window.challenge.callback(value)', token)
        with page.expect_response(lambda res: urlparse(res.url).path == path):
            button.click()
        if token:
            page.wait_for_function('previous => window.widgets > previous', arg=previous)
            expect(submit).to_be_disabled()
        assert requests[-1][0] == path
        assert requests[-1][1].get('turnstile', ['']) == [token]
        return requests[-1]

    print(theme, 'registration and retry', flush=True)
    visit(signup + '?aff=referral')
    fields = page.locator('form input:visible')
    for i, value in enumerate(['member', 'example-pass', 'example-pass', EMAIL, 'abc123']):
        fields.nth(i).fill(value)
    button = page.get_by_role('button', name=re.compile('Send code|Get Verification Code|获取验证码', re.I))
    expect(button).to_be_disabled()
    page.evaluate("window.challenge.callback('expire')")
    expect(button).to_be_enabled()
    page.evaluate("window.challenge['expired-callback']()")
    expect(button).to_be_disabled()
    _, params, _ = send(button, '/api/verification', 'first+token')
    assert params['email'] == [EMAIL]
    _, _, body = send(submit, '/api/user/register', 'second')
    assert body['email'] == EMAIL and body['verification_code'] == 'abc123'
    assert body['aff_code'] == 'referral'
    send(submit, '/api/user/register', 'retry')

    print(theme, 'login and reset', flush=True)
    visit(login)
    fields.nth(0).fill(EMAIL)
    fields.nth(1).fill('example-pass')
    send(submit, '/api/user/login', 'login')
    send(submit, '/api/user/login', 'login-retry')
    visit(reset)
    fields.first.fill(EMAIL)
    _, params, _ = send(submit, '/api/reset_password', 'reset')
    assert params['email'] == [EMAIL]
    send(submit, '/api/reset_password', 'reset-retry')

    print(theme, 'registration settings and verification disabled', flush=True)
    status.update(register_enabled=False, turnstile_check=False, email_verification=False)
    page.evaluate('data => localStorage.setItem("status", JSON.stringify(data))', status)
    visit(signup)
    expect(page.locator('form button[type=submit]')).to_have_count(0)
    assert not page.get_by_role('button', name=re.compile('Send code|Get Verification Code|获取验证码', re.I)).count()
    status.update(register_enabled=True, password_register_enabled=False, github_oauth=True)
    page.evaluate('data => localStorage.setItem("status", JSON.stringify(data))', status)
    visit(signup)
    assert not page.get_by_role('button', name=re.compile('Send code|Get Verification Code|获取验证码', re.I)).count()
    expect(page.locator('form button[type=submit]')).to_have_count(0)
    expect(page.get_by_role('button', name=re.compile('GitHub'))).to_be_visible()
    status.update(password_register_enabled=True, github_oauth=False)
    page.evaluate('data => localStorage.setItem("status", JSON.stringify(data))', status)
    visit(signup)
    expect(fields).to_have_count(3)
    for i, value in enumerate(['member', 'example-pass', 'example-pass']):
        fields.nth(i).fill(value)
    send(submit, '/api/user/register', '')
    assert len(requests) == 8
    assert not errors, errors
    page.close()


with sync_playwright() as driver:
    chrome = driver.chromium.launch()
    for name in ['default', 'classic']:
        exercise(chrome, name)
    chrome.close()
