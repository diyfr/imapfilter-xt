-- Tests du décodage MIME, des comparaisons sans accents et de l'encodage des noms de dossiers.
package.path = './src/?.lua;' .. package.path
local Mime = require('mime')
local U = require('util')

local function eq(a, b, msg)
    assert(a == b, (msg or 'égalité') .. ': attendu ' .. tostring(b) .. ', reçu ' .. tostring(a))
end

-- RFC 2047
eq(Mime.decode_words('=?UTF-8?B?RmFjdHVyZSDDqXTDqQ==?='), 'Facture été', 'encoded-word base64')
eq(Mime.decode_words('=?ISO-8859-1?Q?Caf=E9_cr=E8me?='), 'Café crème', 'encoded-word Q latin1')
eq(Mime.decode_words('=?UTF-8?Q?a?= =?UTF-8?Q?b?='), 'ab', 'mots adjacents')
eq(Mime.decode_words('Bonjour =?UTF-8?Q?Jos=C3=A9?= <j@x.fr>'), 'Bonjour José <j@x.fr>', 'mot au milieu')
eq(Mime.decode_words('texte simple'), 'texte simple', 'texte non encodé')

-- Encodages de transfert et charsets
eq(Mime.decode_part('caf=C3=A9 =\r\nok', 'quoted-printable', 'text/plain'), 'café ok', 'quoted-printable')
eq(Mime.decode_part(U.b64encode('Résumé'), 'base64', 'text/plain'), 'Résumé', 'base64')
eq(Mime.decode_part('caf\233', '7bit', 'text/plain'), 'café', 'latin1 sans charset')
eq(Mime.decode_part('<style>p{}</style><p>Offre&nbsp;sp&eacute;ciale &#233;t&#xE9;</p>', '', 'text/html'),
    'Offre spéciale été', 'html -> texte')
eq(U.b64decode('UsOpc3Vtw6k='), 'Résumé', 'b64decode')

-- Comparaisons insensibles à la casse et aux accents
assert(U.contains('Vos FACTURES de l\'ÉTÉ', 'été'), 'accents et casse')
assert(U.contains('Facture', 'facture'), 'casse')
assert(not U.contains('Facture', 'devis'), 'absence')

-- Noms de dossiers IMAP (UTF-7 modifié)
eq(U.imap_utf7('Entwürfe'), 'Entw&APw-rfe', 'utf7 ü')
eq(U.imap_utf7('Factures été'), 'Factures &AOk-t&AOk-', 'utf7 é')
eq(U.imap_utf7('INBOX/Factures'), 'INBOX/Factures', 'ASCII inchangé')

-- Structure : texte à lire et pièces jointes
local info = Mime.analyze_structure({
    ['1'] = {
        type = 'multipart/mixed'
    },
    ['1.1'] = {
        type = 'text/html',
        encoding = 'base64',
        size = 100
    },
    ['1.2'] = {
        type = 'text/plain',
        encoding = 'quoted-printable',
        size = 50
    },
    ['1.10'] = {
        type = 'application/pdf',
        name = 'facture.pdf',
        size = 5000
    }
})
eq(info.text_part, '1.2', 'text/plain préféré')
eq(info.text_encoding, 'quoted-printable', 'encodage de la partie choisie')
eq(info.has_attachment, true, 'pièce jointe détectée')

info = Mime.analyze_structure({
    ['1'] = {
        type = 'text/plain',
        size = 10
    }
})
eq(info.text_part, '1', 'message simple')
eq(info.has_attachment, false, 'pas de pièce jointe')

info = Mime.analyze_structure({
    ['1'] = {
        type = 'text/plain',
        size = 5000000
    }
}, 1000000)
eq(info.text_part, nil, 'partie trop volumineuse ignorée')

-- Empreinte : indépendante de l'ordre des clés
eq(U.fingerprint(U.canonical({
    a = 1,
    b = {'x', 'y'}
})), U.fingerprint(U.canonical({
    b = {'x', 'y'},
    a = 1
})), 'empreinte déterministe')

print('OK - tests MIME / utilitaires')
