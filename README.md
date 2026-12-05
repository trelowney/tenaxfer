# Spojka

SFTP klient pro Windows 11 postavený kolem jediné věci: **přenos se nikdy nezasekne a vždy naváže tam, kde přestal** – i na mobilním hotspotu, kde spojení padá.

- Navazování po výpadku: hlídá tok dat i keepalive; když data netečou, spojení zahodí a naváže od posledního potvrzeného místa
- Stop / Navázat, pokračování i po zavření aplikace nebo pádu
- Víc souborů naráz, segmentové přenosy (jeden soubor přes víc spojení), limit rychlosti – vše přímo v okně
- Výběr síťového rozhraní (podle jména adaptéru, ne IP)
- Kontrola SHA-256 po dokončení
- Prohlížeč souborů: záložky serverů, heslo i SSH klíč (hesla ve Správci pověření Windows), přetažení z Průzkumníka, přejmenování, mazání, práva

Portable: `Spojka.exe` + složka `Spojka-data` vedle něj.

Vývoj: `go test ./internal/...` (testy navazování proti in-process SFTP serveru přes rozbitou síť), build v CI (`wails build`).
