//! Messages shown to the player (steps, errors, journal) in French, English, Spanish and Portuguese (Latin America).
//! The UI sends the language it uses (`set_language`); English is the fallback.

use std::fmt::Display;
use std::sync::atomic::{AtomicUsize, Ordering};

static LANG: AtomicUsize = AtomicUsize::new(1);

/// The launcher's languages, in the order of each message's texts.
const CODES: [&str; 4] = ["fr", "en", "es", "pt"];

fn index(lang: &str) -> usize {
    match lang.get(..2).unwrap_or("").to_ascii_lowercase().as_str() {
        "fr" => 0,
        "es" => 2,
        "pt" => 3,
        _ => 1,
    }
}

/// fr, en, es, pt (anything else: en).
pub fn set(lang: &str) {
    LANG.store(index(lang), Ordering::Relaxed);
}

/// The launcher language `lang` stands for (a setting or a language tag such as "pt-BR"), English otherwise;
/// an empty `lang` is the language the UI last set.
pub fn code(lang: &str) -> &'static str {
    if lang.is_empty() {
        return CODES[LANG.load(Ordering::Relaxed)];
    }
    CODES[index(lang)]
}

/// The message in the current language.
pub fn t(key: &str) -> &'static str {
    let texts = MESSAGES.iter().find(|(k, _)| *k == key).map(|(_, v)| v).unwrap_or(&[""; 4]);
    texts[LANG.load(Ordering::Relaxed)]
}

/// The message with each `{}` replaced by the next argument.
pub fn tf(key: &str, args: &[&dyn Display]) -> String {
    let mut out = String::new();
    let mut args = args.iter();
    let mut parts = t(key).split("{}").peekable();
    while let Some(part) = parts.next() {
        out.push_str(part);
        if parts.peek().is_some() {
            if let Some(a) = args.next() {
                out.push_str(&a.to_string());
            }
        }
    }
    out
}

type Texts = [&'static str; 4];

#[rustfmt::skip]
const MESSAGES: &[(&str, Texts)] = &[
    // launch steps
    ("step_connecting", ["Connexion au serveur…", "Connecting to the server…", "Conectando con el servidor…", "Conectando ao servidor…"]),
    ("step_preparing", ["Préparation du jeu…", "Preparing the game…", "Preparando el juego…", "Preparando o jogo…"]),
    ("step_launching", ["Lancement de World of Warcraft…", "Starting World of Warcraft…", "Iniciando World of Warcraft…", "Iniciando World of Warcraft…"]),
    ("running", ["Jeu lancé : connectez-vous au royaume", "Game started: log in to the realm", "Juego iniciado: entra al reino", "Jogo iniciado: entre no reino"]),
    ("ready", ["Clé du serveur en place : entrez dans le royaume", "Server key in place: enter the realm", "Clave del servidor lista: entra al reino", "Chave do servidor pronta: entre no reino"]),
    ("closed", ["Le jeu est fermé", "The game is closed", "El juego se cerró", "O jogo foi fechado"]),
    ("not_started", ["Le jeu n'a pas démarré (aucun Wow.exe trouvé en 3 minutes)", "The game did not start (no Wow.exe found within 3 minutes)", "El juego no arrancó (no se encontró Wow.exe en 3 minutos)", "O jogo não iniciou (nenhum Wow.exe encontrado em 3 minutos)"]),
    ("mac_copying", ["Copie du jeu pour Forever (première fois ou après une mise à jour)…", "Copying the game for Forever (first time or after an update)…", "Copiando el juego para Forever (primera vez o tras una actualización)…", "Copiando o jogo para o Forever (primeira vez ou após uma atualização)…"]),
    ("mac_signing", ["Signature de la copie du jeu…", "Signing the game copy…", "Firmando la copia del juego…", "Assinando a cópia do jogo…"]),
    // launch errors
    ("not_installed", ["ce royaume n'est pas encore installé", "this realm is not installed yet", "este reino aún no está instalado", "este reino ainda não está instalado"]),
    ("install_exists", ["un autre dossier est déjà là : {}", "another folder is already there: {}", "ya hay otra carpeta ahí: {}", "já existe outra pasta ali: {}"]),
    ("install_stopped", ["installation annulée", "installation cancelled", "instalación cancelada", "instalação cancelada"]),
    ("install_playing", ["fermez d'abord le jeu", "close the game first", "cierra el juego primero", "feche o jogo primeiro"]),
    ("install_busy", ["une installation est déjà en cours", "an installation is already running", "ya hay una instalación en curso", "já há uma instalação em andamento"]),
    ("no_battle_net", ["Battle.net n'est pas installé sur cet ordinateur", "Battle.net is not installed on this computer", "Battle.net no está instalado en este ordenador", "O Battle.net não está instalado neste computador"]),
    ("already_running", ["le jeu est déjà lancé", "the game is already running", "el juego ya está abierto", "o jogo já está aberto"]),
    ("game_not_found", ["jeu introuvable : choisissez le dossier _forever_ dans les paramètres", "game not found: choose the _forever_ folder in the settings", "juego no encontrado: elige la carpeta _forever_ en los ajustes", "jogo não encontrado: escolha a pasta _forever_ nas configurações"]),
    ("login_first", ["connectez-vous d'abord", "log in first", "inicia sesión primero", "entre na sua conta primeiro"]),
    ("session_expired", ["session expirée : reconnectez-vous", "session expired: log in again", "sesión caducada: vuelve a iniciar sesión", "sessão expirada: entre novamente"]),
    ("session_save", ["enregistrement de la session : {}", "saving the session: {}", "guardando la sesión: {}", "salvando a sessão: {}"]),
    ("launch_failed", ["lancement de {} : {}", "starting {}: {}", "iniciando {}: {}", "iniciando {}: {}"]),
    ("wtf_folder", ["dossier WTF : {}", "WTF folder: {}", "carpeta WTF: {}", "pasta WTF: {}"]),
    ("registry", ["registre : {}", "registry: {}", "registro: {}", "registro: {}"]),
    ("mac_failed", ["{} a échoué : {}", "{} failed: {}", "{} falló: {}", "{} falhou: {}"]),
    ("mac_not_started", ["le jeu n'a pas pu démarrer (open : {})", "the game could not start (open: {})", "el juego no pudo arrancar (open: {})", "o jogo não pôde iniciar (open: {})"]),
    ("mac_module", ["le module Forever ne s'est pas chargé dans le jeu", "the Forever module was not loaded into the game", "el módulo Forever no se cargó en el juego", "o módulo Forever não foi carregado no jogo"]),
    ("mac_key", ["dérivation de la clé du ticket impossible", "could not derive the ticket key", "no se pudo derivar la clave del ticket", "não foi possível derivar a chave do ticket"]),
    ("mac_encrypt", ["chiffrement du ticket impossible ({})", "could not encrypt the ticket ({})", "no se pudo cifrar el ticket ({})", "não foi possível criptografar o ticket ({})"]),
    ("mac_user", ["nom d'utilisateur inconnu", "unknown user name", "nombre de usuario desconocido", "nome de usuário desconhecido"]),
    // server API
    ("address_not_found", ["adresse du serveur introuvable ({})", "server address not found ({})", "dirección del servidor no encontrada ({})", "endereço do servidor não encontrado ({})"]),
    ("unexpected_answer", ["réponse inattendue du serveur", "unexpected answer from the server", "respuesta inesperada del servidor", "resposta inesperada do servidor"]),
    ("authenticator_format", ["le code est les 6 chiffres affichés par votre authentificateur", "the code is the 6 digits your authenticator shows", "el código son los 6 dígitos que muestra tu autenticador", "o código são os 6 dígitos que seu autenticador mostra"]),
    ("authenticator_wrong", ["code incorrect : réessayez avec le code affiché maintenant", "wrong code: try again with the code shown now", "código incorrecto: inténtalo de nuevo con el código que se muestra ahora", "código incorreto: tente de novo com o código mostrado agora"]),
    ("authenticator_expired", ["la connexion a expiré : saisissez de nouveau votre mot de passe", "the login has expired: enter your password again", "el inicio de sesión ha caducado: vuelve a escribir tu contraseña", "o login expirou: digite sua senha novamente"]),
    ("bad_login", ["e-mail ou mot de passe incorrect", "wrong e-mail or password", "correo o contraseña incorrectos", "e-mail ou senha incorretos"]),
    ("remember_refused", ["le serveur refuse la connexion automatique (HTTP {})", "the server refuses automatic login (HTTP {})", "el servidor rechaza el inicio de sesión automático (HTTP {})", "o servidor recusa o login automático (HTTP {})"]),
    ("banned", ["compte banni", "account banned", "cuenta suspendida", "conta banida"]),
    ("server_error", ["erreur du serveur (HTTP {})", "server error (HTTP {})", "error del servidor (HTTP {})", "erro do servidor (HTTP {})"]),
    ("unreachable", ["serveur injoignable", "server unreachable", "servidor inaccesible", "servidor inacessível"]),
    ("network_error", ["erreur réseau : {}", "network error: {}", "error de red: {}", "erro de rede: {}"]),
    ("no_news", ["pas de nouveautés (HTTP {})", "no news (HTTP {})", "sin novedades (HTTP {})", "sem novidades (HTTP {})"]),
    ("no_patch_notes", ["pas de notes de mise à jour (HTTP {})", "no patch notes (HTTP {})", "sin notas del parche (HTTP {})", "sem notas de atualização (HTTP {})"]),
    ("addons_no_game", ["choisissez d'abord le dossier du jeu", "choose the game folder first", "elige primero la carpeta del juego", "escolha primeiro a pasta do jogo"]),
    ("addons_unknown", ["l'addon {} n'est plus dans la liste du serveur", "the addon {} is no longer in the server's list", "el addon {} ya no está en la lista del servidor", "o addon {} não está mais na lista do servidor"]),
    ("unknown_game", ["jeu inconnu : {}", "unknown game: {}", "juego desconocido: {}", "jogo desconhecido: {}"]),
    ("unexpected_site", ["réponse inattendue du site", "unexpected answer from the website", "respuesta inesperada del sitio", "resposta inesperada do site"]),
    // PC checks and setup
    ("wine_system", ["Wine (système)", "Wine (system)", "Wine (sistema)", "Wine (sistema)"]),
    ("no_resolve", ["{} ne se résout pas", "{} does not resolve", "{} no se resuelve", "{} não é resolvido"]),
    ("hosts_wrong", ["{} → {} (attendu {})", "{} → {} (expected {})", "{} → {} (se esperaba {})", "{} → {} (esperado {})"]),
    ("hosts_missing", ["{} n'est pas dans le fichier hosts", "{} is not in the hosts file", "{} no está en el archivo hosts", "{} não está no arquivo hosts"]),
    ("cert_store_unreadable", ["magasin de certificats illisible", "certificate store unreadable", "almacén de certificados ilegible", "repositório de certificados ilegível"]),
    ("cert_ok_windows", ["certificat du serveur reconnu par Windows", "server certificate trusted by Windows", "certificado del servidor reconocido por Windows", "certificado do servidor reconhecido pelo Windows"]),
    ("cert_missing", ["certificat du serveur non installé", "server certificate not installed", "certificado del servidor no instalado", "certificado do servidor não instalado"]),
    ("cert_ok_macos", ["certificat du serveur approuvé par macOS", "server certificate trusted by macOS", "certificado del servidor aprobado por macOS", "certificado do servidor aprovado pelo macOS"]),
    ("cert_not_trusted", ["certificat du serveur non approuvé", "server certificate not trusted", "certificado del servidor no aprobado", "certificado do servidor não aprovado"]),
    ("cert_ok_prefix", ["certificat installé dans le préfixe Wine", "certificate installed in the Wine prefix", "certificado instalado en el prefijo de Wine", "certificado instalado no prefixo do Wine"]),
    ("prefix_missing", ["préfixe Wine pas encore créé", "Wine prefix not created yet", "prefijo de Wine aún no creado", "prefixo do Wine ainda não criado"]),
    ("cert_not_in_prefix", ["certificat absent du préfixe Wine", "certificate missing from the Wine prefix", "certificado ausente del prefijo de Wine", "certificado ausente do prefixo do Wine"]),
    ("hosts_not_needed", ["{} → {} : le launcher y dirige le jeu (aucune entrée hosts)", "{} → {}: the launcher points the game there (no hosts entry)", "{} → {}: el launcher dirige el juego allí (sin entrada en hosts)", "{} → {}: o launcher aponta o jogo para lá (sem entrada no hosts)"]),
    ("bad_portal", ["portail invalide", "invalid portal", "portal no válido", "portal inválido"]),
    ("admin_refused", ["autorisation administrateur refusée", "administrator permission refused", "permiso de administrador denegado", "permissão de administrador recusada"]),
    ("install_wait", ["attente de l'installation impossible", "could not wait for the installation", "no se pudo esperar a la instalación", "não foi possível aguardar a instalação"]),
    ("install_failed", ["échec de l'installation (code {})", "installation failed (code {})", "la instalación falló (código {})", "a instalação falhou (código {})"]),
    ("hosts_prompt", ["Forever Launcher : ajout du serveur dans le fichier hosts.", "Forever Launcher: adding the server to the hosts file.", "Forever Launcher: añadiendo el servidor al archivo hosts.", "Forever Launcher: adicionando o servidor ao arquivo hosts."]),
    ("hosts_refused", ["autorisation refusée pour le fichier hosts", "permission refused for the hosts file", "permiso denegado para el archivo hosts", "permissão recusada para o arquivo hosts"]),
    ("hosts_write_failed", ["écriture du fichier hosts impossible : {}", "could not write the hosts file: {}", "no se pudo escribir el archivo hosts: {}", "não foi possível gravar o arquivo hosts: {}"]),
    ("hosts_write_failed_pkexec", ["écriture du fichier hosts impossible (pkexec)", "could not write the hosts file (pkexec)", "no se pudo escribir el archivo hosts (pkexec)", "não foi possível gravar o arquivo hosts (pkexec)"]),
    ("cert_trust_failed", ["certificat non approuvé : {}", "certificate not trusted: {}", "certificado no aprobado: {}", "certificado não aprovado: {}"]),
    ("prefix_error", ["préfixe {} : {}", "prefix {}: {}", "prefijo {}: {}", "prefixo {}: {}"]),
    ("wine_not_found", ["wine est introuvable", "wine not found", "no se encontró wine", "wine não encontrado"]),
    ("umu_not_found", ["umu-run est introuvable (paquet umu-launcher)", "umu-run not found (umu-launcher package)", "no se encontró umu-run (paquete umu-launcher)", "umu-run não encontrado (pacote umu-launcher)"]),
    ("proton_not_found", ["Proton introuvable : {}", "Proton not found: {}", "Proton no encontrado: {}", "Proton não encontrado: {}"]),
    ("command_failed", ["{} a échoué : {}", "{} failed: {}", "{} falló: {}", "{} falhou: {}"]),
    // key patcher (journal)
    ("bad_public_key", ["clé publique du serveur invalide", "invalid server public key", "clave pública del servidor no válida", "chave pública do servidor inválida"]),
    ("bad_region_group", ["groupe de région invalide (2-12, sauf 9)", "invalid region group (2-12, except 9)", "grupo de región no válido (2-12, excepto 9)", "grupo de região inválido (2-12, exceto 9)"]),
    ("write_refused", ["écriture refusée", "write refused", "escritura rechazada", "gravação recusada"]),
    ("verify_failed", ["vérification échouée", "check failed", "verificación fallida", "verificação falhou"]),
    ("memory_changed", ["la mémoire a changé pendant l'écriture", "memory changed while writing", "la memoria cambió durante la escritura", "a memória mudou durante a gravação"]),
    ("key_restored", ["clé du serveur remise en place", "server key put back", "clave del servidor restablecida", "chave do servidor restaurada"]),
    ("key_write_error", ["écriture de la clé : {}", "writing the key: {}", "escribiendo la clave: {}", "gravando a chave: {}"]),
    ("key_store_freed", ["magasin de clés libéré, nouvelle recherche à la prochaine connexion", "key store freed, searching again at the next login", "almacén de claves liberado, nueva búsqueda en el próximo inicio de sesión", "repositório de chaves liberado, nova busca no próximo login"]),
    ("game_process", ["processus du jeu : PID {}", "game process: PID {}", "proceso del juego: PID {}", "processo do jogo: PID {}"]),
    ("key_written", ["clé du serveur écrite (groupe {})", "server key written (group {})", "clave del servidor escrita (grupo {})", "chave do servidor gravada (grupo {})"]),
    ("key_write_retry", ["écriture de la clé : {}, nouvel essai", "writing the key: {}, retrying", "escribiendo la clave: {}, reintentando", "gravando a chave: {}, tentando de novo"]),
    ("news_redirected", ["Breaking News du jeu : celles du serveur", "game's Breaking News: the server's", "Breaking News del juego: las del servidor", "Breaking News do jogo: as do servidor"]),
    ("news_not_found", ["Breaking News : adresse introuvable dans ce client, celles de Blizzard restent", "Breaking News: address not found in this client, Blizzard's stay", "Breaking News: dirección no encontrada en este cliente, quedan las de Blizzard", "Breaking News: endereço não encontrado neste cliente, ficam as da Blizzard"]),
    ("waiting_realm", ["en attente de l'entrée dans le royaume…", "waiting for the realm login…", "esperando la entrada al reino…", "aguardando a entrada no reino…"]),
    ("many_key_stores", ["{} magasins de clés à la fois : attente", "{} key stores at once: waiting", "{} almacenes de claves a la vez: esperando", "{} repositórios de chaves ao mesmo tempo: aguardando"]),
    // bot chat (Ollama)
    ("bots_busy", ["le chat des bots est déjà en cours de réglage", "bot chat is already being set up", "el chat de los bots ya se está configurando", "o chat dos bots já está sendo configurado"]),
    ("bots_finding", ["Recherche d'Ollama…", "Looking for Ollama…", "Buscando Ollama…", "Procurando o Ollama…"]),
    ("bots_download_start", ["Ollama n'est pas installé : téléchargement…", "Ollama is not installed: downloading it…", "Ollama no está instalado: descargándolo…", "O Ollama não está instalado: baixando…"]),
    ("bots_download", ["Téléchargement d'Ollama… {} / {}", "Downloading Ollama… {} / {}", "Descargando Ollama… {} / {}", "Baixando o Ollama… {} / {}"]),
    ("bots_unpacking", ["Décompression d'Ollama…", "Unpacking Ollama…", "Descomprimiendo Ollama…", "Descompactando o Ollama…"]),
    ("bots_starting", ["Démarrage d'Ollama…", "Starting Ollama…", "Iniciando Ollama…", "Iniciando o Ollama…"]),
    ("bots_pulling", ["Téléchargement du modèle {}…", "Downloading the model {}…", "Descargando el modelo {}…", "Baixando o modelo {}…"]),
    ("bots_pulling_bytes", ["Téléchargement du modèle {}… {} / {}", "Downloading the model {}… {} / {}", "Descargando el modelo {}… {} / {}", "Baixando o modelo {}… {} / {}"]),
    ("bots_pull_incomplete", ["téléchargement du modèle interrompu", "the model download stopped before the end", "la descarga del modelo se interrumpió", "o download do modelo foi interrompido"]),
    ("bots_alias", ["Les bots utiliseront {}…", "Pointing the bots at {}…", "Los bots usarán {}…", "Os bots vão usar {}…"]),
    ("bots_warming", ["Chargement de {} en mémoire (la première fois prend un moment)…", "Loading {} into memory (the first time takes a while)…", "Cargando {} en memoria (la primera vez tarda un poco)…", "Carregando {} na memória (a primeira vez demora um pouco)…"]),
    ("bots_ready", ["Chat des bots activé avec {}", "Bot chat is on with {}", "Chat de los bots activado con {}", "Chat dos bots ligado com {}"]),
    ("bots_removing", ["Suppression de {}…", "Removing {}…", "Eliminando {}…", "Removendo {}…"]),
    ("bots_bad_model", ["nom de modèle invalide", "invalid model name", "nombre de modelo no válido", "nome de modelo inválido"]),
    ("bots_no_build", ["pas de version d'Ollama pour ce système : installez-le depuis ollama.com", "no Ollama build for this system: install it from ollama.com", "no hay versión de Ollama para este sistema: instálalo desde ollama.com", "não há versão do Ollama para este sistema: instale pelo ollama.com"]),
    ("bots_checksum", ["le téléchargement d'Ollama est abîmé (somme de contrôle), réessayez", "the Ollama download is damaged (checksum), try again", "la descarga de Ollama está dañada (suma de control), inténtalo de nuevo", "o download do Ollama está corrompido (checksum), tente de novo"]),
    ("bots_unpack_failed", ["décompression d'Ollama impossible ({})", "could not unpack Ollama ({})", "no se pudo descomprimir Ollama ({})", "não foi possível descompactar o Ollama ({})"]),
    ("bots_not_started", ["Ollama n'a pas démarré (voir {})", "Ollama did not start (see {})", "Ollama no arrancó (ver {})", "O Ollama não iniciou (veja {})"]),
    ("bots_ollama_error", ["Ollama : {}", "Ollama: {}", "Ollama: {}", "Ollama: {}"]),
    // Server tab (website admin API)
    ("admin_no_website", ["aucun site web configuré pour ce serveur", "no website configured for this server", "no hay sitio web configurado para este servidor", "nenhum site configurado para este servidor"]),
    ("admin_forbidden", ["ce compte n'est pas administrateur du serveur", "this account is not a server administrator", "esta cuenta no es administradora del servidor", "esta conta não é administradora do servidor"]),
    ("admin_not_supported", ["le site ne peut pas démarrer ni arrêter ce serveur (pas d'orchestrateur)", "the website cannot start or stop this server (no orchestrator)", "el sitio no puede iniciar ni detener este servidor (sin orquestador)", "o site não pode iniciar nem parar este servidor (sem orquestrador)"]),
    ("admin_players_online", ["des joueurs sont en ligne : {}", "players are online: {}", "hay jugadores conectados: {}", "há jogadores online: {}"]),
    ("admin_refused_by_site", ["refusé par le site : {}", "refused by the website: {}", "rechazado por el sitio: {}", "recusado pelo site: {}"]),
    ("admin_http", ["erreur du site (HTTP {})", "website error (HTTP {})", "error del sitio (HTTP {})", "erro do site (HTTP {})"]),
    ("admin_unreachable", ["site injoignable", "website unreachable", "sitio inaccesible", "site inacessível"]),
    ("admin_settings_not_supported", ["le site ne peut pas modifier les réglages de ce serveur (pas d'orchestrateur)", "the website cannot change this server's settings (no orchestrator)", "el sitio no puede cambiar los ajustes de este servidor (sin orquestador)", "o site não pode alterar as configurações deste servidor (sem orquestrador)"]),
    ("bots_srv_pull_running", ["un téléchargement de modèle est déjà en cours sur le serveur", "a model download is already running on the server", "ya hay una descarga de modelo en curso en el servidor", "já há um download de modelo em andamento no servidor"]),
    ("bots_srv_model_active", ["c'est le modèle utilisé par les bots : choisissez-en un autre avant de le supprimer", "the bots use this model: select another one before deleting it", "los bots usan este modelo: elige otro antes de eliminarlo", "os bots usam este modelo: escolha outro antes de excluí-lo"]),
    ("bots_srv_model_not_installed", ["ce modèle n'est pas installé sur le serveur : téléchargez-le d'abord", "this model is not installed on the server: download it first", "este modelo no está instalado en el servidor: descárgalo primero", "este modelo não está instalado no servidor: baixe-o primeiro"]),
    ("bots_srv_model_missing", ["modèle introuvable sur le serveur", "model not found on the server", "modelo no encontrado en el servidor", "modelo não encontrado no servidor"]),
    ("bots_srv_not_supported", ["le site ne peut pas gérer l'Ollama du serveur (il ne tourne pas dans son cluster)", "the website cannot manage the server's Ollama (it does not run in its cluster)", "el sitio no puede gestionar el Ollama del servidor (no se ejecuta en su clúster)", "o site não pode gerenciar o Ollama do servidor (ele não roda no cluster)"]),
    ("admin_invalid", ["demande invalide", "invalid request", "solicitud no válida", "pedido inválido"]),
    ("update_none", ["aucune mise à jour en attente : vérifiez de nouveau", "no update waiting: check again", "no hay ninguna actualización pendiente: vuelve a comprobar", "nenhuma atualização pendente: verifique novamente"]),
    ("update_playing", ["quittez le jeu pour mettre à jour le launcher", "quit the game to update the launcher", "cierra el juego para actualizar el launcher", "feche o jogo para atualizar o launcher"]),
    ("update_failed", ["mise à jour impossible : {}", "could not update: {}", "no se pudo actualizar: {}", "não foi possível atualizar: {}"]),
];

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn every_message_has_four_texts_with_the_same_placeholders() {
        for (key, texts) in MESSAGES {
            let n = texts[0].matches("{}").count();
            for text in texts {
                assert!(!text.is_empty(), "{key}");
                assert_eq!(text.matches("{}").count(), n, "{key}: {text}");
            }
        }
    }

    #[test]
    fn formats_in_the_chosen_language() {
        set("es-419");
        assert_eq!(tf("server_error", &[&503]), "error del servidor (HTTP 503)");
        set("pt-BR");
        assert_eq!(t("banned"), "conta banida");
        set("de");
        assert_eq!(t("banned"), "account banned");
        set("fr");
    }
}
