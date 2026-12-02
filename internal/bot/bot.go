package bot

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"herokubot/internal/heroku"
	"herokubot/internal/telegram"
)

var (
	errNotLoggedIn = errors.New("Please run /login <HEROKU_API_KEY> first.")
	appNameRe      = regexp.MustCompile(`^[a-z][a-z0-9-]{1,40}$`)
	procTypeRe     = regexp.MustCompile(`^[a-z0-9_-]{1,30}$`)
	ansiEscapeRe   = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07]*(\x07|\x1b\\)|\x1b[@-_]`)
)

const helpText = `🤖 Heroku Controller Bot

/login <API_KEY> - Heroku login
/logout - Logout
/githublogin <TOKEN> - Connect a read-only GitHub token
/githublogout - Disconnect GitHub
/me - Account info
/apps - List apps (with buttons)
/newapp [name] [GitHub URL] - Create a new Heroku app and deploy source
/createapp [name] [GitHub URL] - Alias for /newapp
/deleteapp <app> - Permanently delete an app (confirmation required)
/restart <app> - Restart all dynos
/logs <app> - Send the last 100 log lines as a .log file
/deploy <app> [GitHub URL] - Deploy an uploaded archive or GitHub repository
/redeploy <app> - Fetch the latest saved GitHub source and redeploy
/checkupdates <app> - Check whether the saved GitHub source has new commits
/dynos <app> - List dynos
/scale <app> <type> <qty> - e.g. /scale myapp worker 1
/config <app> - Config vars (values masked)
/setconfig <app> <KEY> <VALUE> - Config var set
/delconfig <app> <KEY> - Config var delete
/maintenance <app> <on|off>`

const homeText = `🚀 Heroku Control

Manage your apps, deployments, and runtime from Telegram.
Choose an option below, or send /help for commands.

First time here? Connect your Heroku account to get started.`

// Bot Telegram aur Heroku ko jodta hai.
type Bot struct {
	tg      *telegram.Client
	hk      *heroku.Client
	allowed map[int64]bool

	mu            sync.RWMutex
	keys          map[int64]string // Telegram user ID -> Heroku API key
	githubTokens  map[int64]string
	repos         map[string]string
	revisions     map[string]string
	pendingDeploy map[int64]string
	menuMessages  map[int64]int
	keyStore      *keyStore
	botAppName    string
}

func New(tg *telegram.Client, hk *heroku.Client, allowed map[int64]bool, botToken, botAppName string) *Bot {
	store, err := newKeyStore(".heroku-bot-key-store", botToken)
	if err != nil {
		log.Printf("key store: %v", err)
		store = nil
	}
	keys := map[int64]string{}
	if store != nil {
		keys, err = store.Load()
		if err != nil {
			log.Printf("key store load: %v", err)
			keys = map[int64]string{}
		}
	}
	repos := map[string]string{}
	if store != nil {
		if err := store.LoadJSON(".heroku-bot-repos", "BOT_GITHUB_REPOS", &repos); err != nil {
			log.Printf("GitHub source store load: %v", err)
			repos = map[string]string{}
		}
	}
	githubTokens := map[int64]string{}
	if store != nil {
		if err := store.LoadJSON(".heroku-bot-github-token-store", "BOT_ENCRYPTED_GITHUB_TOKENS", &githubTokens); err != nil {
			log.Printf("GitHub token store load: %v", err)
			githubTokens = map[int64]string{}
		}
	}
	revisions := map[string]string{}
	if store != nil {
		if err := store.LoadJSON(".heroku-bot-revisions", "BOT_GITHUB_REVISIONS", &revisions); err != nil {
			log.Printf("GitHub revision store load: %v", err)
			revisions = map[string]string{}
		}
	}
	return &Bot{
		tg:            tg,
		hk:            hk,
		allowed:       allowed,
		keys:          keys,
		githubTokens:  githubTokens,
		repos:         repos,
		revisions:     revisions,
		pendingDeploy: map[int64]string{},
		menuMessages:  map[int64]int{},
		keyStore:      store,
		botAppName:    botAppName,
	}
}

// Run updates poll karta rehta hai jab tak ctx cancel na ho.
func (b *Bot) Run(ctx context.Context) {
	offset := 0
	for ctx.Err() == nil {
		updates, err := b.tg.GetUpdates(ctx, offset, 50)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("getUpdates: %v", err)
			select {
			case <-time.After(3 * time.Second):
			case <-ctx.Done():
				return
			}
			continue
		}
		for _, u := range updates {
			offset = u.UpdateID + 1
			go b.handle(ctx, u)
		}
	}
}

func (b *Bot) handle(ctx context.Context, u telegram.Update) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic: %v", r)
		}
	}()
	switch {
	case u.Message != nil:
		b.handleMessage(ctx, u.Message)
	case u.CallbackQuery != nil:
		b.handleCallback(ctx, u.CallbackQuery)
	}
}

// ---------------- helpers ----------------

func (b *Bot) send(ctx context.Context, chatID int64, text string, markup *telegram.InlineKeyboardMarkup) {
	if err := b.tg.SendMessage(ctx, chatID, truncateTail(text, 4000), markup); err != nil {
		log.Printf("send: %v", err)
	}
}

func (b *Bot) showMenu(ctx context.Context, chatID int64, messageID int, text string, markup *telegram.InlineKeyboardMarkup) {
	b.mu.RLock()
	if messageID == 0 {
		messageID = b.menuMessages[chatID]
	}
	b.mu.RUnlock()

	if messageID != 0 {
		editMarkup := markup
		if editMarkup == nil {
			editMarkup = &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{}}
		}
		if err := b.tg.EditMessageTextWithMarkup(ctx, chatID, messageID, text, editMarkup); err == nil {
			b.mu.Lock()
			b.menuMessages[chatID] = messageID
			b.mu.Unlock()
			return
		} else if strings.Contains(err.Error(), "message is not modified") {
			b.mu.Lock()
			b.menuMessages[chatID] = messageID
			b.mu.Unlock()
			return
		} else {
			log.Printf("edit menu message %d: %v", messageID, err)
		}
	}

	b.sendNewMenu(ctx, chatID, text, markup)
}

func (b *Bot) sendNewMenu(ctx context.Context, chatID int64, text string, markup *telegram.InlineKeyboardMarkup) {
	newMessageID, err := b.tg.SendMessageWithID(ctx, chatID, truncateTail(text, 4000), markup)
	if err != nil {
		log.Printf("send menu: %v", err)
		return
	}
	b.mu.Lock()
	b.menuMessages[chatID] = newMessageID
	b.mu.Unlock()
}

func (b *Bot) sendLogFile(ctx context.Context, chatID int64, app, logs string) {
	if logs == "" {
		logs = "(No logs available)"
	}
	fileName := fmt.Sprintf("%s-%s.log", app, time.Now().UTC().Format("20060102-150405"))
	if err := b.tg.SendDocument(ctx, chatID, fileName, logs); err != nil {
		log.Printf("sendLogFile: %v", err)
		b.send(ctx, chatID, "❌ Could not send the log file: "+err.Error(), nil)
	}
}

func (b *Bot) apiKey(uid int64) (string, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	key, ok := b.keys[uid]
	if !ok {
		return "", errNotLoggedIn
	}
	return key, nil
}

func (b *Bot) githubToken(uid int64) string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.githubTokens[uid]
}

func cloneKeys(keys map[int64]string) map[int64]string {
	copy := make(map[int64]string, len(keys))
	for uid, key := range keys {
		copy[uid] = key
	}
	return copy
}

func (b *Bot) persistGitHubTokens(ctx context.Context, herokuKey string, tokens map[int64]string) error {
	if b.keyStore == nil {
		return errors.New("encrypted GitHub token store is unavailable")
	}
	if err := b.keyStore.SaveJSON(".heroku-bot-github-token-store", tokens); err != nil {
		return err
	}
	if b.botAppName == "" {
		return nil
	}
	if err := validApp(b.botAppName); err != nil {
		return fmt.Errorf("invalid BOT_APP_NAME: %w", err)
	}
	if herokuKey == "" {
		return errors.New("log in to Heroku to persist the GitHub token across dyno restarts")
	}
	encrypted, err := b.keyStore.EncryptedJSON(tokens)
	if err != nil {
		return err
	}
	return b.hk.SetConfigVar(ctx, herokuKey, b.botAppName, "BOT_ENCRYPTED_GITHUB_TOKENS", &encrypted)
}

func (b *Bot) persistKeys(ctx context.Context, herokuKey string, keys map[int64]string) error {
	if b.keyStore == nil {
		return errors.New("encrypted key store is unavailable")
	}
	if err := b.keyStore.Save(keys); err != nil {
		return err
	}
	if b.botAppName == "" {
		return nil
	}
	if err := validApp(b.botAppName); err != nil {
		return fmt.Errorf("invalid BOT_APP_NAME: %w", err)
	}
	encrypted, err := b.keyStore.Encrypted(keys)
	if err != nil {
		return err
	}
	return b.hk.SetConfigVar(ctx, herokuKey, b.botAppName, "BOT_ENCRYPTED_KEYS", &encrypted)
}

// truncateTail keeps the last n characters of text (within the Telegram limit).
func truncateTail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

func appMenu(app string) *telegram.InlineKeyboardMarkup {
	btn := func(label, action string) telegram.InlineKeyboardButton {
		return telegram.InlineKeyboardButton{Text: label, CallbackData: action + "|" + app}
	}
	return &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{
		{btn("⟳ ʀᴇsᴛᴀʀᴛ", "restart"), btn("▤ ʟᴏɢs", "logs")},
		{btn("📊 Dynos", "dynos"), btn("⌘ ᴅᴇᴘʟᴏʏ", "deploy_to")},
		{btn("♻️ Redeploy", "redeploy"), btn("🔎 Updates", "updates")},
		{btn("⚙ ᴄᴏɴғɪɢ", "config"), btn("🔧 Maintenance ON", "mnt_on")},
		{btn("✅ Maintenance OFF", "mnt_off")},
		{btn("🗑️ Delete app", "delete")},
		{btn("▣ ᴀᴘᴘs", "menu_apps")},
	}}
}

func homeMenu() *telegram.InlineKeyboardMarkup {
	return &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{
		{{Text: "▣ ᴀᴘᴘs", CallbackData: "menu|apps"}, {Text: "➕ Create app", CallbackData: "menu|create"}},
		{{Text: "⌘ ᴅᴇᴘʟᴏʏ", CallbackData: "menu|deploy"}, {Text: "🔐 Heroku login", CallbackData: "menu|login"}},
		{{Text: "🔑 GitHub setup", CallbackData: "menu|github"}},
		{{Text: "❔ Help", CallbackData: "menu|help"}},
	}}
}

func helpMenu() *telegram.InlineKeyboardMarkup {
	return &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{
		{{Text: "🏠 Main menu", CallbackData: "menu|home"}},
	}}
}

func appListMenu(apps []heroku.App, action string) *telegram.InlineKeyboardMarkup {
	rows := make([][]telegram.InlineKeyboardButton, 0, (len(apps)+1)/2+1)
	for i := 0; i < len(apps); i += 2 {
		row := []telegram.InlineKeyboardButton{{
			Text:         "📦 " + apps[i].Name,
			CallbackData: action + "|" + apps[i].Name,
		}}
		if i+1 < len(apps) {
			row = append(row, telegram.InlineKeyboardButton{
				Text:         "📦 " + apps[i+1].Name,
				CallbackData: action + "|" + apps[i+1].Name,
			})
		}
		rows = append(rows, row)
	}
	rows = append(rows, []telegram.InlineKeyboardButton{{Text: "🏠 Main menu", CallbackData: "menu|home"}})
	return &telegram.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func validApp(app string) error {
	if !appNameRe.MatchString(app) {
		return fmt.Errorf("%q is not a valid Heroku app name", app)
	}
	return nil
}

// ---------------- actions (commands aur buttons dono use karte hain) ----------------

func (b *Bot) actRestart(ctx context.Context, uid int64, app string) (string, error) {
	key, err := b.apiKey(uid)
	if err != nil {
		return "", err
	}
	if err := validApp(app); err != nil {
		return "", err
	}
	if err := b.hk.RestartAll(ctx, key, app); err != nil {
		return "", err
	}
	return fmt.Sprintf("🔄 Restarting %s.", app), nil
}

func (b *Bot) actLogs(ctx context.Context, uid int64, app string) (string, error) {
	key, err := b.apiKey(uid)
	if err != nil {
		return "", err
	}
	if err := validApp(app); err != nil {
		return "", err
	}
	logs, err := b.hk.Logs(ctx, key, app, 100)
	if err != nil {
		return "", err
	}
	if logs == "" {
		return "", nil
	}
	return logs, nil
}

func (b *Bot) actDynos(ctx context.Context, uid int64, app string) (string, error) {
	key, err := b.apiKey(uid)
	if err != nil {
		return "", err
	}
	if err := validApp(app); err != nil {
		return "", err
	}
	dynos, err := b.hk.Dynos(ctx, key, app)
	if err != nil {
		return "", err
	}
	if len(dynos) == 0 {
		return "No dynos are running.", nil
	}
	var sb strings.Builder
	for _, d := range dynos {
		fmt.Fprintf(&sb, "• %s — %s (%s)\n", d.Name, d.State, d.Size)
	}
	return strings.TrimSpace(sb.String()), nil
}

func (b *Bot) actConfig(ctx context.Context, uid int64, app string) (string, error) {
	key, err := b.apiKey(uid)
	if err != nil {
		return "", err
	}
	if err := validApp(app); err != nil {
		return "", err
	}
	vars, err := b.hk.ConfigVars(ctx, key, app)
	if err != nil {
		return "", err
	}
	if len(vars) == 0 {
		return "No config variables found.", nil
	}
	names := make([]string, 0, len(vars))
	for name := range vars {
		names = append(names, name)
	}
	sort.Strings(names)
	var sb strings.Builder
	for _, name := range names {
		value := []rune(vars[name])
		if len(value) > 3 {
			value = value[:3]
		}
		fmt.Fprintf(&sb, "%s = %s***\n", name, string(value))
	}
	return strings.TrimSpace(sb.String()), nil
}

func (b *Bot) actMaintenance(ctx context.Context, uid int64, app string, on bool) (string, error) {
	key, err := b.apiKey(uid)
	if err != nil {
		return "", err
	}
	if err := validApp(app); err != nil {
		return "", err
	}
	if err := b.hk.SetMaintenance(ctx, key, app, on); err != nil {
		return "", err
	}
	state := "OFF"
	if on {
		state = "ON"
	}
	return fmt.Sprintf("🔧 %s maintenance %s.", app, state), nil
}

func (b *Bot) listApps(ctx context.Context, uid, chat int64, action string, messageID int) {
	key, err := b.apiKey(uid)
	if err != nil {
		b.showMenu(ctx, chat, messageID, "🔒 "+err.Error(), helpMenu())
		return
	}
	apps, err := b.hk.Apps(ctx, key)
	if err != nil {
		b.showMenu(ctx, chat, messageID, "❌ "+err.Error(), helpMenu())
		return
	}
	if len(apps) == 0 {
		b.showMenu(ctx, chat, messageID, "No Heroku apps found yet. Create one to get started.", homeMenu())
		return
	}
	sort.Slice(apps, func(i, j int) bool { return apps[i].Name < apps[j].Name })
	prompt := "📱 Select an app to manage:"
	if action == "deploy_to" {
		prompt = "🚀 Select an app to deploy to:"
	}
	b.showMenu(ctx, chat, messageID, prompt, appListMenu(apps, action))
}

func (b *Bot) handleDeployDocument(ctx context.Context, uid, chat int64, document *telegram.Document) {
	b.mu.RLock()
	app, pending := b.pendingDeploy[uid]
	b.mu.RUnlock()
	if !pending {
		b.send(ctx, chat, "Send /deploy <app> first, then upload the deployment archive.", nil)
		return
	}

	name := strings.ToLower(document.FileName)
	if !strings.HasSuffix(name, ".zip") && !strings.HasSuffix(name, ".tar.gz") && !strings.HasSuffix(name, ".tgz") {
		b.send(ctx, chat, "❌ Please upload a .zip, .tar.gz, or .tgz archive.", nil)
		return
	}
	if document.FileSize > 20<<20 {
		b.send(ctx, chat, "❌ Archive must be 20 MB or smaller.", nil)
		return
	}

	data, _, err := b.tg.DownloadFile(ctx, document.FileID)
	if err != nil {
		b.send(ctx, chat, "❌ Could not download the archive: "+err.Error(), nil)
		return
	}
	b.clearPendingDeploy(uid)
	b.deployArchive(ctx, uid, chat, app, data)
}

func (b *Bot) handleDeployURL(ctx context.Context, uid, chat int64, app, rawURL string) {
	key, err := b.apiKey(uid)
	if err != nil {
		b.send(ctx, chat, "🔒 "+err.Error(), nil)
		return
	}
	messageID, err := b.tg.SendTerminalMessageWithID(ctx, chat,
		terminalHTML(fmt.Sprintf("$ deploy %s\n[1/4] Resolving GitHub source...", app)))
	if err != nil {
		log.Printf("send deploy monitor: %v", err)
		return
	}
	b.deployGitHubWithStatus(ctx, uid, key, chat, app, rawURL, messageID)
}

func (b *Bot) deployGitHubWithStatus(ctx context.Context, uid int64, key string, chat int64, app, rawURL string, messageID int) {
	b.editDeployMonitor(ctx, chat, messageID, fmt.Sprintf("$ deploy %s\n[1/4] Resolving and downloading GitHub source...", app))
	token := b.githubToken(uid)
	revision, revisionErr := githubLatestCommit(ctx, rawURL, token)
	downloadURL := rawURL
	if revisionErr == nil {
		downloadURL, revisionErr = githubSourceAtCommit(rawURL, revision)
	}
	if revisionErr != nil {
		log.Printf("could not pin GitHub source for %s: %v", app, revisionErr)
	}
	data, err := downloadGitHubArchive(ctx, downloadURL, token)
	if err != nil {
		b.editDeployMonitor(ctx, chat, messageID, fmt.Sprintf("$ deploy %s\n❌ Source download failed: %v", app, err))
		return
	}
	b.clearPendingDeploy(uid)
	if !b.deployArchiveWithStatus(ctx, key, chat, app, data, messageID, "Source: GitHub archive downloaded.") {
		return
	}
	if err := b.saveRepo(ctx, key, app, rawURL); err != nil {
		b.send(ctx, chat, "⚠️ Deployment succeeded, but the GitHub source could not be saved for /redeploy: "+err.Error(), nil)
		return
	}
	if revisionErr != nil {
		if err := b.saveRevision(ctx, key, app, ""); err != nil {
			log.Printf("clear GitHub revision for %s: %v", app, err)
		}
		return
	}
	if err := b.saveRevision(ctx, key, app, revision); err != nil {
		b.send(ctx, chat, "⚠️ Deployment succeeded, but its GitHub commit could not be saved for update checks: "+err.Error(), nil)
	}
}

func (b *Bot) deployArchive(ctx context.Context, uid, chat int64, app string, data []byte) {
	key, err := b.apiKey(uid)
	if err != nil {
		b.send(ctx, chat, "🔒 "+err.Error(), nil)
		return
	}
	messageID, err := b.tg.SendTerminalMessageWithID(ctx, chat,
		terminalHTML(fmt.Sprintf("$ deploy %s\n[1/4] Preparing uploaded archive...", app)))
	if err != nil {
		log.Printf("send deploy monitor: %v", err)
		return
	}
	b.deployArchiveWithStatus(ctx, key, chat, app, data, messageID, "Source: uploaded archive received.")
}

func (b *Bot) deployArchiveWithStatus(ctx context.Context, key string, chat int64, app string, data []byte, messageID int, initialStatus string) bool {
	b.editDeployMonitor(ctx, chat, messageID, fmt.Sprintf("$ deploy %s\n%s\n[2/4] Preparing Heroku source archive...", app, initialStatus))
	data, err := normalizeHerokuArchive(data)
	if err != nil {
		b.editDeployMonitor(ctx, chat, messageID, fmt.Sprintf("$ deploy %s\n❌ Could not prepare source archive: %v", app, err))
		return false
	}
	b.editDeployMonitor(ctx, chat, messageID, fmt.Sprintf("$ deploy %s\n%s\n[3/4] Registering source with Heroku...", app, initialStatus))
	source, err := b.hk.CreateSource(ctx, key)
	if err != nil {
		b.editDeployMonitor(ctx, chat, messageID, fmt.Sprintf("$ deploy %s\n❌ Could not register source: %v", app, err))
		return false
	}
	b.editDeployMonitor(ctx, chat, messageID, fmt.Sprintf("$ deploy %s\n%s\n[3/4] Uploading gzip-compressed tar archive...", app, initialStatus))
	if err := b.hk.UploadSource(ctx, source.SourceBlob.PutURL, data); err != nil {
		b.editDeployMonitor(ctx, chat, messageID, fmt.Sprintf("$ deploy %s\n❌ Source upload failed: %v", app, err))
		return false
	}
	b.editDeployMonitor(ctx, chat, messageID, fmt.Sprintf("$ deploy %s\n%s\n[4/4] Starting Heroku build...", app, initialStatus))
	build, err := b.hk.CreateBuild(ctx, key, app, source.SourceBlob.GetURL)
	if err != nil {
		b.editDeployMonitor(ctx, chat, messageID, fmt.Sprintf("$ deploy %s\n❌ Could not start build: %v", app, err))
		return false
	}
	return b.watchBuild(ctx, key, chat, app, build, messageID) == "succeeded"
}

func (b *Bot) watchBuild(ctx context.Context, key string, chat int64, app string, build *heroku.Build, messageID int) string {
	var output string
	status := build.Status
	lastText := ""
	updateTerminal := func(text string) {
		if text == lastText {
			return
		}
		b.editDeployMonitor(ctx, chat, messageID, text)
		lastText = text
	}
	deadline := time.NewTimer(20 * time.Minute)
	defer deadline.Stop()
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()

	for {
		if build.OutputStreamURL != "" {
			if latest, err := b.hk.BuildOutput(ctx, build.OutputStreamURL); err == nil {
				output = latest
			} else {
				log.Printf("build output %s: %v", build.ID, err)
			}
		}
		updateTerminal(renderBuildTerminal(app, build.ID, status, output))
		if status == "succeeded" || status == "failed" || status == "canceled" {
			return status
		}

		select {
		case <-ctx.Done():
			updateTerminal(renderBuildTerminal(app, build.ID, "monitor stopped", output))
			return "monitor stopped"
		case <-deadline.C:
			updateTerminal(renderBuildTerminal(app, build.ID, "still running (monitor timed out)", output))
			return "timeout"
		case <-ticker.C:
			latest, err := b.hk.GetBuild(ctx, key, app, build.ID)
			if err != nil {
				log.Printf("get build %s: %v", build.ID, err)
				continue
			}
			build = latest
			status = latest.Status
		}
	}
}

func renderBuildTerminal(app, buildID, status, output string) string {
	var terminal strings.Builder
	output = cleanTerminalOutput(output)
	fmt.Fprintf(&terminal, "$ heroku builds --app %s\nBuild: %s\nStatus: %s\n\n", app, buildID, status)
	if output == "" {
		terminal.WriteString("Waiting for build output...")
	} else {
		terminal.WriteString(output)
	}
	return truncateTail(terminal.String(), 3800)
}

func cleanTerminalOutput(output string) string {
	output = ansiEscapeRe.ReplaceAllString(output, "")
	output = strings.ReplaceAll(output, "\r\n", "\n")
	output = strings.ReplaceAll(output, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return -1
		}
		return r
	}, output)
}

func (b *Bot) editDeployMonitor(ctx context.Context, chat int64, messageID int, text string) {
	if err := b.tg.EditTerminalMessage(ctx, chat, messageID, terminalHTML(text)); err != nil {
		log.Printf("edit deploy monitor: %v", err)
	}
}

func (b *Bot) editPlainMessage(ctx context.Context, chat int64, messageID int, text string) {
	if err := b.tg.EditMessageText(ctx, chat, messageID, text); err != nil {
		log.Printf("edit message: %v", err)
	}
}

func terminalHTML(text string) string {
	text = cleanTerminalOutput(text)
	runes := []rune(text)
	start, escapedSize := len(runes), 0
	for start > 0 {
		nextSize := len(html.EscapeString(string(runes[start-1])))
		if escapedSize+nextSize > 3800 {
			break
		}
		escapedSize += nextSize
		start--
	}
	return "<blockquote>" + html.EscapeString(string(runes[start:])) + "</blockquote>"
}

func (b *Bot) clearPendingDeploy(uid int64) {
	b.mu.Lock()
	delete(b.pendingDeploy, uid)
	b.mu.Unlock()
}

func (b *Bot) redeploy(ctx context.Context, uid, chat int64, app string) {
	if _, err := b.apiKey(uid); err != nil {
		b.send(ctx, chat, "🔒 "+err.Error(), nil)
		return
	}
	if err := validApp(app); err != nil {
		b.send(ctx, chat, "❌ "+err.Error(), nil)
		return
	}
	b.mu.RLock()
	sourceURL := b.repos[app]
	b.mu.RUnlock()
	if sourceURL == "" {
		b.send(ctx, chat, "No GitHub source is saved for "+app+". Deploy it once with /deploy "+app+" <GitHub URL>. ZIP-only deployments need a new archive upload.", nil)
		return
	}
	b.handleDeployURL(ctx, uid, chat, app, sourceURL)
}

func (b *Bot) checkUpdates(ctx context.Context, uid, chat int64, app string) {
	if _, err := b.apiKey(uid); err != nil {
		b.send(ctx, chat, "🔒 "+err.Error(), nil)
		return
	}
	if err := validApp(app); err != nil {
		b.send(ctx, chat, "❌ "+err.Error(), nil)
		return
	}
	b.mu.RLock()
	sourceURL, deployedRevision := b.repos[app], b.revisions[app]
	b.mu.RUnlock()
	if sourceURL == "" {
		b.send(ctx, chat, "No GitHub source is saved for "+app+". Deploy it with /deploy "+app+" <GitHub URL> first.", nil)
		return
	}
	latest, err := githubLatestCommit(ctx, sourceURL, b.githubToken(uid))
	if err != nil {
		b.send(ctx, chat, "❌ Could not check GitHub updates: "+err.Error(), nil)
		return
	}
	if deployedRevision == "" {
		b.send(ctx, chat, "No deployed commit is recorded for "+app+". Run /redeploy "+app+" once, then check again.", nil)
		return
	}
	if latest == deployedRevision {
		b.send(ctx, chat, "✅ "+app+" is up to date at "+shortRevision(latest)+".", nil)
		return
	}
	b.send(ctx, chat, fmt.Sprintf("⬆️ Update available for %s: deployed %s, latest %s. Run /redeploy %s to deploy it.",
		app, shortRevision(deployedRevision), shortRevision(latest), app), nil)
}

func shortRevision(revision string) string {
	if len(revision) > 12 {
		return revision[:12]
	}
	return revision
}

func (b *Bot) saveRepo(ctx context.Context, herokuKey, app, sourceURL string) error {
	b.mu.Lock()
	if b.repos[app] == sourceURL {
		b.mu.Unlock()
		return nil
	}
	b.repos[app] = sourceURL
	repos := cloneStringMap(b.repos)
	b.mu.Unlock()
	return b.persistRepos(ctx, herokuKey, repos)
}

func (b *Bot) saveRevision(ctx context.Context, herokuKey, app, revision string) error {
	b.mu.Lock()
	if revision == "" {
		delete(b.revisions, app)
	} else {
		b.revisions[app] = revision
	}
	revisions := cloneStringMap(b.revisions)
	b.mu.Unlock()
	if b.keyStore == nil {
		return errors.New("encrypted GitHub revision store is unavailable")
	}
	if err := b.keyStore.SaveJSON(".heroku-bot-revisions", revisions); err != nil {
		return err
	}
	if b.botAppName == "" {
		return nil
	}
	encrypted, err := b.keyStore.EncryptedJSON(revisions)
	if err != nil {
		return err
	}
	return b.hk.SetConfigVar(ctx, herokuKey, b.botAppName, "BOT_GITHUB_REVISIONS", &encrypted)
}

func (b *Bot) removeRepo(ctx context.Context, herokuKey, app string) error {
	b.mu.Lock()
	_, repoExists := b.repos[app]
	_, revisionExists := b.revisions[app]
	if !repoExists && !revisionExists {
		b.mu.Unlock()
		return nil
	}
	delete(b.repos, app)
	repos := cloneStringMap(b.repos)
	delete(b.revisions, app)
	revisions := cloneStringMap(b.revisions)
	b.mu.Unlock()
	if err := b.persistRepos(ctx, herokuKey, repos); err != nil {
		return err
	}
	if b.keyStore == nil {
		return errors.New("encrypted GitHub revision store is unavailable")
	}
	if err := b.keyStore.SaveJSON(".heroku-bot-revisions", revisions); err != nil {
		return err
	}
	if b.botAppName != "" {
		encrypted, err := b.keyStore.EncryptedJSON(revisions)
		if err != nil {
			return err
		}
		return b.hk.SetConfigVar(ctx, herokuKey, b.botAppName, "BOT_GITHUB_REVISIONS", &encrypted)
	}
	return nil
}

func (b *Bot) persistRepos(ctx context.Context, herokuKey string, repos map[string]string) error {
	if b.keyStore == nil {
		return errors.New("encrypted GitHub source store is unavailable")
	}
	if err := b.keyStore.SaveJSON(".heroku-bot-repos", repos); err != nil {
		return err
	}
	if b.botAppName == "" {
		return nil
	}
	encrypted, err := b.keyStore.EncryptedJSON(repos)
	if err != nil {
		return err
	}
	return b.hk.SetConfigVar(ctx, herokuKey, b.botAppName, "BOT_GITHUB_REPOS", &encrypted)
}

func cloneStringMap(values map[string]string) map[string]string {
	copy := make(map[string]string, len(values))
	for key, value := range values {
		copy[key] = value
	}
	return copy
}

func (b *Bot) createApp(ctx context.Context, uid, chat int64, args []string) {
	key, err := b.apiKey(uid)
	if err != nil {
		b.send(ctx, chat, "🔒 "+err.Error(), nil)
		return
	}
	name := ""
	if len(args) > 0 {
		name = args[0]
		if err := validApp(name); err != nil {
			b.send(ctx, chat, "❌ "+err.Error(), nil)
			return
		}
	}
	command := "$ heroku apps:create"
	if name != "" {
		command += " " + name
	}
	messageID, err := b.tg.SendTerminalMessageWithID(ctx, chat, terminalHTML(command+"\nCreating app..."))
	if err != nil {
		log.Printf("send create-app monitor: %v", err)
		return
	}
	app, err := b.hk.CreateApp(ctx, key, name)
	if err != nil {
		b.editDeployMonitor(ctx, chat, messageID, command+"\n❌ "+err.Error())
		return
	}

	if len(args) == 2 {
		b.deployGitHubWithStatus(ctx, uid, key, chat, app.Name, args[1], messageID)
		return
	}
	b.mu.Lock()
	b.pendingDeploy[uid] = app.Name
	b.mu.Unlock()
	b.editDeployMonitor(ctx, chat, messageID,
		fmt.Sprintf("%s\n✔ App created: %s\n\n$ waiting for source\nUpload a .zip/.tar.gz archive or send a GitHub URL.", command, app.Name))
}

func (b *Bot) requestAppDelete(ctx context.Context, uid, chat int64, appName string, menuMessageIDs ...int) {
	messageID := 0
	if len(menuMessageIDs) > 0 {
		messageID = menuMessageIDs[0]
	}
	key, err := b.apiKey(uid)
	if err != nil {
		b.showMenu(ctx, chat, messageID, "🔒 "+err.Error(), helpMenu())
		return
	}
	if err := validApp(appName); err != nil {
		b.showMenu(ctx, chat, messageID, "❌ "+err.Error(), helpMenu())
		return
	}
	app, err := b.hk.GetApp(ctx, key, appName)
	if err != nil {
		b.showMenu(ctx, chat, messageID, "❌ "+err.Error(), appMenu(appName))
		return
	}

	markup := &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{
		{{Text: "🗑️ Delete permanently", CallbackData: "delete_confirm|" + app.Name}},
		{{Text: "Cancel", CallbackData: "delete_cancel|" + app.Name}},
	}}
	b.showMenu(ctx, chat, messageID, fmt.Sprintf("⚠️ Permanently delete Heroku app %q and its app data? This cannot be undone.", app.Name), markup)
}

func (b *Bot) confirmAppDelete(ctx context.Context, uid, chat int64, messageID int, app string) {
	if err := validApp(app); err != nil {
		b.showMenu(ctx, chat, messageID, "❌ "+err.Error(), helpMenu())
		return
	}
	key, err := b.apiKey(uid)
	if err != nil {
		b.showMenu(ctx, chat, messageID, "🔒 "+err.Error(), helpMenu())
		return
	}

	b.showMenu(ctx, chat, messageID, "Deleting "+app+" permanently...", nil)
	if err := b.hk.DeleteApp(ctx, key, app); err != nil {
		b.showMenu(ctx, chat, messageID, "❌ Could not delete "+app+": "+err.Error(), appMenu(app))
		return
	}
	result := "🗑️ Heroku app " + app + " was permanently deleted."
	if err := b.removeRepo(ctx, key, app); err != nil {
		log.Printf("remove GitHub source for deleted app %s: %v", app, err)
		result += "\n⚠️ Could not clear its saved GitHub source: " + err.Error()
	}
	b.showMenu(ctx, chat, messageID, result+"\n\nChoose what to do next:", homeMenu())
}

// ---------------- message handling ----------------

func (b *Bot) handleMessage(ctx context.Context, m *telegram.Message) {
	if m.From == nil {
		return
	}
	uid, chat := m.From.ID, m.Chat.ID
	if !b.allowed[uid] {
		b.send(ctx, chat, "⛔ You are not authorized.", nil)
		return
	}
	if m.Document != nil {
		b.handleDeployDocument(ctx, uid, chat, m.Document)
		return
	}
	if !strings.HasPrefix(m.Text, "/") {
		b.mu.RLock()
		app, pending := b.pendingDeploy[uid]
		b.mu.RUnlock()
		if pending && strings.TrimSpace(m.Text) != "" {
			b.handleDeployURL(ctx, uid, chat, app, m.Text)
		}
		return
	}

	fields := strings.Fields(m.Text)
	cmd := strings.ToLower(strings.TrimPrefix(fields[0], "/"))
	if i := strings.Index(cmd, "@"); i >= 0 {
		cmd = cmd[:i]
	}
	args := fields[1:]

	// Reply helper: send errors with an ❌ prefix.
	reply := func(text string, err error) {
		if err != nil {
			if errors.Is(err, errNotLoggedIn) {
				b.send(ctx, chat, "🔒 "+err.Error(), nil)
			} else {
				b.send(ctx, chat, "❌ "+err.Error(), nil)
			}
			return
		}
		b.send(ctx, chat, text, nil)
	}
	usage := func(s string) { b.send(ctx, chat, "Use: "+s, nil) }

	switch cmd {
	case "start":
		b.sendNewMenu(ctx, chat, homeText, homeMenu())

	case "help":
		b.showMenu(ctx, chat, 0, helpText, helpMenu())

	case "githublogin":
		_ = b.tg.DeleteMessage(ctx, chat, m.MessageID)
		if len(args) != 1 {
			usage("/githublogin <FINE_GRAINED_TOKEN>")
			return
		}
		account, err := GitHubAccount(ctx, args[0])
		if err != nil {
			reply("", err)
			return
		}
		b.mu.Lock()
		b.githubTokens[uid] = args[0]
		tokens := cloneKeys(b.githubTokens)
		b.mu.Unlock()
		herokuKey, _ := b.apiKey(uid)
		statusID, statusErr := b.tg.SendMessageWithID(ctx, chat, "✅ GitHub token verified. Saving encrypted credentials...", nil)
		if statusErr != nil {
			log.Printf("send GitHub login status: %v", statusErr)
		}
		if err := b.persistGitHubTokens(ctx, herokuKey, tokens); err != nil {
			log.Printf("GitHub token store save: %v", err)
			text := "✅ Connected to GitHub as " + account + "\n⚠️ Could not guarantee durable token storage: " + err.Error()
			if statusErr == nil {
				b.editPlainMessage(ctx, chat, statusID, text)
			} else {
				b.send(ctx, chat, text, nil)
			}
			return
		}
		note := ""
		if b.botAppName == "" {
			note = "\nSet BOT_APP_NAME on Heroku for persistence across dyno restarts."
		}
		text := "✅ Connected to GitHub as " + account + ". Read-only access is enabled." + note
		if statusErr == nil {
			b.editPlainMessage(ctx, chat, statusID, text)
		} else {
			b.send(ctx, chat, text, nil)
		}

	case "githublogout":
		if len(args) != 0 {
			usage("/githublogout")
			return
		}
		herokuKey, _ := b.apiKey(uid)
		b.mu.Lock()
		delete(b.githubTokens, uid)
		tokens := cloneKeys(b.githubTokens)
		b.mu.Unlock()
		statusID, statusErr := b.tg.SendMessageWithID(ctx, chat, "Clearing saved GitHub credentials...", nil)
		if statusErr != nil {
			log.Printf("send GitHub logout status: %v", statusErr)
		}
		if err := b.persistGitHubTokens(ctx, herokuKey, tokens); err != nil {
			log.Printf("GitHub token store save: %v", err)
			text := "GitHub token removed from memory, but persistent storage could not be updated: " + err.Error()
			if statusErr == nil {
				b.editPlainMessage(ctx, chat, statusID, text)
			} else {
				b.send(ctx, chat, text, nil)
			}
			return
		}
		if statusErr == nil {
			b.editPlainMessage(ctx, chat, statusID, "👋 GitHub disconnected.")
		} else {
			b.send(ctx, chat, "👋 GitHub disconnected.", nil)
		}

	case "login":
		// Delete the API key message immediately.
		_ = b.tg.DeleteMessage(ctx, chat, m.MessageID)
		if len(args) != 1 {
			usage("/login <HEROKU_API_KEY>")
			return
		}
		acc, err := b.hk.Account(ctx, args[0])
		if err != nil {
			reply("", fmt.Errorf("Login failed: %w", err))
			return
		}
		b.mu.Lock()
		b.keys[uid] = args[0]
		keys := cloneKeys(b.keys)
		b.mu.Unlock()
		statusID, statusErr := b.tg.SendMessageWithID(ctx, chat, "✅ Login verified. Saving encrypted credentials...", nil)
		if statusErr != nil {
			log.Printf("send login status: %v", statusErr)
		}
		if err := b.persistKeys(ctx, args[0], keys); err != nil {
			log.Printf("key store save: %v", err)
			text := "✅ Logged in as " + acc.Email + "\n⚠️ The API key could not be saved persistently: " + err.Error()
			if statusErr == nil {
				b.editPlainMessage(ctx, chat, statusID, text)
			} else {
				b.send(ctx, chat, text, nil)
			}
			return
		}
		note := ""
		if b.botAppName == "" {
			note = "\nSet BOT_APP_NAME on Heroku for persistence across dyno restarts."
		}
		text := "✅ Logged in as " + acc.Email + "\n(Your API key message was deleted.)" + note
		if statusErr == nil {
			b.editPlainMessage(ctx, chat, statusID, text)
		} else {
			b.send(ctx, chat, text, nil)
		}

	case "logout":
		key, _ := b.apiKey(uid)
		b.mu.Lock()
		delete(b.keys, uid)
		keys := cloneKeys(b.keys)
		b.mu.Unlock()
		statusID, statusErr := b.tg.SendMessageWithID(ctx, chat, "Clearing saved login...", nil)
		if statusErr != nil {
			log.Printf("send logout status: %v", statusErr)
		}
		if key != "" {
			if err := b.persistKeys(ctx, key, keys); err != nil {
				log.Printf("key store save: %v", err)
				text := "👋 Logged out, but the persistent key store could not be updated: " + err.Error()
				if statusErr == nil {
					b.editPlainMessage(ctx, chat, statusID, text)
				} else {
					b.send(ctx, chat, text, nil)
				}
				return
			}
		} else if b.keyStore != nil {
			if err := b.keyStore.Save(keys); err != nil {
				log.Printf("key store save: %v", err)
			}
		}
		if statusErr == nil {
			b.editPlainMessage(ctx, chat, statusID, "👋 Logged out.")
		} else {
			b.send(ctx, chat, "👋 Logged out.", nil)
		}

	case "me":
		key, err := b.apiKey(uid)
		if err != nil {
			reply("", err)
			return
		}
		acc, err := b.hk.Account(ctx, key)
		if err != nil {
			reply("", err)
			return
		}
		reply(fmt.Sprintf("📧 %s\n🆔 %s\n✔️ Verified: %v", acc.Email, acc.ID, acc.Verified), nil)

	case "apps":
		b.listApps(ctx, uid, chat, "app", 0)

	case "newapp", "createapp":
		if len(args) > 2 {
			usage("/newapp [app-name] [GitHub URL]")
			return
		}
		b.createApp(ctx, uid, chat, args)

	case "restart":
		if len(args) != 1 {
			usage("/restart <app>")
			return
		}
		reply(b.actRestart(ctx, uid, args[0]))

	case "logs":
		if len(args) != 1 {
			usage("/logs <app>")
			return
		}
		logs, err := b.actLogs(ctx, uid, args[0])
		if err != nil {
			reply("", err)
			return
		}
		b.sendLogFile(ctx, chat, args[0], logs)

	case "dynos":
		if len(args) != 1 {
			usage("/dynos <app>")
			return
		}
		reply(b.actDynos(ctx, uid, args[0]))

	case "scale":
		if len(args) != 3 {
			usage("/scale <app> <type> <qty>")
			return
		}
		qty, convErr := strconv.Atoi(args[2])
		if convErr != nil || qty < 0 {
			usage("/scale <app> <type> <qty>  (qty must be a number)")
			return
		}
		key, err := b.apiKey(uid)
		if err == nil {
			err = validApp(args[0])
		}
		if err == nil && !procTypeRe.MatchString(args[1]) {
			err = fmt.Errorf("%q is not a valid process type", args[1])
		}
		if err == nil {
			err = b.hk.Scale(ctx, key, args[0], args[1], qty)
		}
		reply(fmt.Sprintf("📈 %s: %s = %d", args[0], args[1], qty), err)

	case "config":
		if len(args) != 1 {
			usage("/config <app>")
			return
		}
		text, err := b.actConfig(ctx, uid, args[0])
		if err != nil {
			reply("", err)
			return
		}
		reply(text, nil)

	case "setconfig":
		// Delete this sensitive value message.
		_ = b.tg.DeleteMessage(ctx, chat, m.MessageID)
		if len(args) < 3 {
			usage("/setconfig <app> <KEY> <VALUE>")
			return
		}
		value := strings.Join(args[2:], " ")
		key, err := b.apiKey(uid)
		if err == nil {
			err = validApp(args[0])
		}
		if err == nil {
			err = b.hk.SetConfigVar(ctx, key, args[0], args[1], &value)
		}
		reply(fmt.Sprintf("✅ %s: %s was set (the app will restart).", args[0], args[1]), err)

	case "delconfig":
		if len(args) != 2 {
			usage("/delconfig <app> <KEY>")
			return
		}
		key, err := b.apiKey(uid)
		if err == nil {
			err = validApp(args[0])
		}
		if err == nil {
			err = b.hk.SetConfigVar(ctx, key, args[0], args[1], nil)
		}
		reply(fmt.Sprintf("🗑️ %s: %s was deleted.", args[0], args[1]), err)

	case "deploy":
		if len(args) < 1 || len(args) > 2 {
			usage("/deploy <app> [GitHub URL]")
			return
		}
		if _, err := b.apiKey(uid); err != nil {
			reply("", err)
			return
		}
		if err := validApp(args[0]); err != nil {
			reply("", err)
			return
		}
		if len(args) == 2 {
			b.handleDeployURL(ctx, uid, chat, args[0], args[1])
			return
		}
		b.mu.Lock()
		b.pendingDeploy[uid] = args[0]
		b.mu.Unlock()
		b.send(ctx, chat, "📦 Upload a .zip/.tar.gz archive or send a GitHub repository/archive URL to deploy to "+args[0]+".", nil)

	case "redeploy":
		if len(args) != 1 {
			usage("/redeploy <app>")
			return
		}
		b.redeploy(ctx, uid, chat, args[0])

	case "checkupdates":
		if len(args) != 1 {
			usage("/checkupdates <app>")
			return
		}
		b.checkUpdates(ctx, uid, chat, args[0])

	case "deleteapp":
		if len(args) != 1 {
			usage("/deleteapp <app>")
			return
		}
		b.requestAppDelete(ctx, uid, chat, args[0])

	case "maintenance":
		mode := ""
		if len(args) == 2 {
			mode = strings.ToLower(args[1])
		}
		if mode != "on" && mode != "off" {
			usage("/maintenance <app> <on|off>")
			return
		}
		reply(b.actMaintenance(ctx, uid, args[0], mode == "on"))
	}
}

// ---------------- button callbacks ----------------

func (b *Bot) handleCallback(ctx context.Context, q *telegram.CallbackQuery) {
	_ = b.tg.AnswerCallback(ctx, q.ID)
	if q.Message == nil || !b.allowed[q.From.ID] {
		return
	}
	chat, uid := q.Message.Chat.ID, q.From.ID

	action, app, ok := strings.Cut(q.Data, "|")
	if !ok {
		return
	}

	var (
		text string
		err  error
	)
	switch action {
	case "menu":
		switch app {
		case "home":
			b.showMenu(ctx, chat, q.Message.MessageID, homeText, homeMenu())
		case "apps":
			b.listApps(ctx, uid, chat, "app", q.Message.MessageID)
		case "deploy":
			b.listApps(ctx, uid, chat, "deploy_to", q.Message.MessageID)
		case "create":
			b.showMenu(ctx, chat, q.Message.MessageID, "➕ Creating a new Heroku app...", helpMenu())
			b.createApp(ctx, uid, chat, nil)
		case "login":
			b.showMenu(ctx, chat, q.Message.MessageID, "🔐 Connect Heroku\n\nCreate a Heroku API key, then send /login <API_KEY> in this private chat. The bot deletes the command message after receiving it.", helpMenu())
		case "github":
			b.showMenu(ctx, chat, q.Message.MessageID, "🔑 GitHub read-only access\n\nCreate a fine-grained token with Contents: Read-only, then send /githublogin <TOKEN> in this private chat. The token message is deleted after it is received.", helpMenu())
		case "help":
			b.showMenu(ctx, chat, q.Message.MessageID, helpText, helpMenu())
		}
		return
	case "app":
		if err := validApp(app); err != nil {
			b.send(ctx, chat, "❌ "+err.Error(), nil)
			return
		}
		b.showMenu(ctx, chat, q.Message.MessageID, "📦 "+app+"\n\nChoose an action:", appMenu(app))
		return
	case "menu_apps":
		b.listApps(ctx, uid, chat, "app", q.Message.MessageID)
		return
	case "deploy_to":
		if _, err := b.apiKey(uid); err != nil {
			b.send(ctx, chat, "🔒 "+err.Error(), nil)
			return
		}
		if err := validApp(app); err != nil {
			b.send(ctx, chat, "❌ "+err.Error(), nil)
			return
		}
		b.mu.Lock()
		b.pendingDeploy[uid] = app
		b.mu.Unlock()
		b.showMenu(ctx, chat, q.Message.MessageID,
			"🚀 Deploy to "+app+"\n\nUpload a .zip/.tar.gz archive or send a GitHub repository, branch, or archive URL.",
			&telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{
				{{Text: "⬅️ Back to apps", CallbackData: "menu_apps"}},
				{{Text: "🏠 Main menu", CallbackData: "menu|home"}},
			}})
		return
	case "redeploy":
		b.redeploy(ctx, uid, chat, app)
		return
	case "updates":
		b.checkUpdates(ctx, uid, chat, app)
		return
	case "delete":
		b.requestAppDelete(ctx, uid, chat, app, q.Message.MessageID)
		return
	case "delete_confirm":
		b.confirmAppDelete(ctx, uid, chat, q.Message.MessageID, app)
		return
	case "delete_cancel":
		b.showMenu(ctx, chat, q.Message.MessageID, "📦 "+app+"\n\nDeletion cancelled. Choose an action:", appMenu(app))
		return
	case "restart":
		text, err = b.actRestart(ctx, uid, app)
	case "logs":
		text, err = b.actLogs(ctx, uid, app)
	case "dynos":
		text, err = b.actDynos(ctx, uid, app)
	case "config":
		text, err = b.actConfig(ctx, uid, app)
	case "mnt_on":
		text, err = b.actMaintenance(ctx, uid, app, true)
	case "mnt_off":
		text, err = b.actMaintenance(ctx, uid, app, false)
	default:
		return
	}
	if err != nil {
		prefix := "❌ "
		if errors.Is(err, errNotLoggedIn) {
			prefix = "🔒 "
		}
		b.send(ctx, chat, prefix+err.Error(), nil)
		return
	}
	if action == "logs" {
		b.sendLogFile(ctx, chat, app, text)
		return
	}
	b.send(ctx, chat, text, nil)
}
