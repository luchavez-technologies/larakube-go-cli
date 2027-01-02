<?php
// Writes what the LaraKube CLI sends to a database, for TestSendsWhatTheLaraKubeCLISends.
// Usage: php answers.php <LaraKube CLI checkout> > answers.json
require $argv[1].'/vendor/autoload.php';
use App\Enums\DatabaseDriver;
$answers = [];
foreach (['postgres', 'mysql', 'mariadb'] as $engine) {
    $driver = DatabaseDriver::from($engine);
    $password = '0123456789abcdef0123456789abcdef';
    $answers[] = ['engine' => $engine, 'sql' => $driver->commonsTenantSql('web_blog', 'web_blog', $password), 'address' => $driver->connectionUrl('web_blog', $password, "$engine.larakube-plex.svc.cluster.local", 'web_blog'), 'extra' => $engine === 'postgres' ? $driver->commonsTenantSql('web_audit_blog', 'web_blog', null) : '', 'admin' => $driver->commonsAdminClient()];
}
echo json_encode($answers, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES), "\n";
