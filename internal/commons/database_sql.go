package commons

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// The engines a server can share.
const (
	Postgres = "postgres"
	MySQL    = "mysql"
	MariaDB  = "mariadb"
)

// longestMySQLUser is MySQL's own limit on the name of a login.
const longestMySQLUser = 32

// engine is how one kind of database is talked to.
type engine struct {
	port, scheme string
	// admin is the program that reads SQL as the database's administrator, and check one that logs in with the
	// name and database it is given and a password it reads.
	admin, check string
}

func engineOf(name string) (engine, bool) {
	switch name {
	case Postgres:
		// Over the network, because Postgres lets anyone in who is already inside its container.
		return engine{
			"5432", "postgresql", `psql -U postgres -v ON_ERROR_STOP=1`,
			`IFS= read -r PGPASSWORD; export PGPASSWORD; psql -h "$(hostname -i | cut -d" " -f1)" -U "$1" -d "$2" -tAc "select 1"`,
		}, true
	case MySQL, MariaDB:
		program := map[string]string{MySQL: "mysql", MariaDB: "mariadb"}[name]

		return engine{
			"3306", "mysql", program + ` -uroot -p"$MYSQL_ROOT_PASSWORD"`,
			`IFS= read -r MYSQL_PWD; export MYSQL_PWD; ` + program + ` -h 127.0.0.1 -u "$1" "$2" -e "select 1"`,
		}, true
	default:
		return engine{}, false
	}
}

// User is the name an app logs in with. On MySQL and MariaDB a long one is shortened, and ends in a few
// characters of its own so that two apps with similar names never share a login.
func (l DatabaseLogin) User() string {
	if l.Engine == Postgres || len(l.Name) <= longestMySQLUser {
		return l.Name
	}
	hash := sha256.Sum256([]byte(l.Name))

	return l.Name[:longestMySQLUser-9] + "_" + hex.EncodeToString(hash[:4])
}

// createSQL makes a database and its login, or puts an existing login back to the password. It can run any
// number of times. With keep, someone else sets the password: an existing login keeps its own, and a new one
// has the password given here only until then. Postgres can make one that has none yet.
func (l DatabaseLogin) createSQL(database, password string, keep bool) string {
	user := l.User()
	if l.Engine != Postgres {
		lines := []string{
			fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;", database),
			fmt.Sprintf("CREATE USER IF NOT EXISTS '%s'@'%%' IDENTIFIED BY '%s';", user, password),
		}
		if !keep {
			lines = append(lines, fmt.Sprintf("ALTER USER '%s'@'%%' IDENTIFIED BY '%s';", user, password))
		}

		return strings.Join(append(lines,
			fmt.Sprintf("GRANT ALL PRIVILEGES ON `%s`.* TO '%s'@'%%';", database, user),
			"FLUSH PRIVILEGES;",
		), "\n")
	}

	create := fmt.Sprintf(`CREATE ROLE "%s" LOGIN`, user)
	if !keep {
		create += fmt.Sprintf(" PASSWORD '%s'", password)
	}
	lines := []string{fmt.Sprintf("DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '%s') THEN %s; END IF; END $$;", user, create)}
	if !keep {
		lines = append(lines, fmt.Sprintf(`ALTER ROLE "%s" PASSWORD '%s';`, user, password))
	}

	return strings.Join(append(lines,
		fmt.Sprintf(`SELECT 'CREATE DATABASE "%s" OWNER "%s"' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = '%s')\gexec`, database, user, database),
		fmt.Sprintf(`ALTER DATABASE "%s" OWNER TO "%s";`, database, user),
		fmt.Sprintf(`GRANT ALL PRIVILEGES ON DATABASE "%s" TO "%s";`, database, user),
		fmt.Sprintf(`\connect "%s"`, database),
		fmt.Sprintf(`ALTER SCHEMA public OWNER TO "%s";`, user),
	), "\n")
}

// grantSQL gives the login what else its app asks for. A role someone can log in with is never given: it
// could be another app's.
func (l DatabaseLogin) grantSQL() string {
	var lines []string
	for _, role := range l.Roles {
		lines = append(lines,
			fmt.Sprintf(`DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '%s') THEN CREATE ROLE "%s" NOLOGIN; END IF; `+
				`IF (SELECT rolcanlogin OR rolsuper FROM pg_roles WHERE rolname = '%s') THEN RAISE EXCEPTION 'role %s can log in, so it is not granted'; END IF; END $$;`,
				role, role, role, role),
			fmt.Sprintf(`GRANT "%s" TO "%s";`, role, l.User()))
	}
	if l.CreatesDatabases {
		lines = append(lines, fmt.Sprintf(`ALTER ROLE "%s" CREATEDB;`, l.User()))
	}

	return strings.Join(lines, "\n")
}

// address is where the app finds its database, login included.
func (l DatabaseLogin) address(user, password string) string {
	kind, _ := engineOf(l.Engine)

	return kind.scheme + "://" + user + ":" + password + "@" + l.Host() + ":" + kind.port + "/" + l.Name
}
