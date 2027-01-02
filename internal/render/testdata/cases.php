<?php
// Renders every package in many situations with the LaraKube CLI's own renderer, for compare_test.go.
// Usage: php cases.php <LaraKube CLI checkout> <folder of packages> <file to write>
[$self, $cli, $apps, $out] = $argv;
require "$cli/vendor/autoload.php";
$app = require "$cli/bootstrap/app.php";
$app->make(Illuminate\Contracts\Console\Kernel::class)->bootstrap();
use App\Apps\{ManifestRenderer, RenderContext, PartLimits};
use LaraKube\AppSchema\AppSpec;
$r = new ManifestRenderer; $f = fopen($out, 'w'); $n = 0; $bad = [];
foreach (glob("$apps/*/app.yaml") as $file) {
    $dir = dirname($file); $slug = basename($dir); $spec = AppSpec::fromDirectory($dir);
    $base = ['host' => "$slug.example.com", 'instance' => "$slug-example-com", 'environment' => 'production'];
    $inputs = [];
    foreach ($spec->inputs as $i) if (! array_key_exists('default', $i)) $inputs[$i['key']] = 'sample-'.$i['key'];
    $base['inputs'] = $inputs;
    $bind = fn (string $source, ?string $engine = null) => array_map(fn () => ['source' => $source] + ($engine ? ['engine' => $engine] : []), array_diff_key($spec->requires, ['app' => 1]));
    $all = ['inputs' => $inputs];
    $base['bindings'] = $bind('commons'); unset($base['bindings']['headless_chrome']);
    $c = [
        'usual' => [], 'local' => ['environment' => 'local'], 'nothing bound' => ['bindings' => []], 'no instance' => ['instance' => ''],
        'long name' => ['host' => str_repeat('very-long-name.', 3).'example.com', 'instance' => AppSpec::instanceSlugFromHost(str_repeat('very-long-name.', 3).'example.com')],
        'rented' => ['guestToken' => '01abcdefghjkmnpqrstvwxyz23'],
        'do' => ['clusterType' => 'managed', 'cloudProvider' => 'do'], 'aws' => ['clusterType' => 'managed', 'cloudProvider' => 'eks'], 'gcp' => ['clusterType' => 'managed', 'cloudProvider' => 'GKE'],
        'vpn' => ['vpnOnly' => true, 'proxied' => true], 'vpn, other rule' => ['vpnOnly' => true, 'vpnMiddleware' => 'ns-vpn@kubernetescrd', 'forwardAuthMiddleware' => 'ns-auth@kubernetescrd'],
        'more addresses' => ['aliasHosts' => ["$slug.example.com", 'a.example.net', 'b.example.net', 'a.example.net'], 'certResolver' => 'letsencrypt-dns'],
        'no digests' => ['includeDigests' => false], 'other commons' => ['plexNamespace' => 'my-plex'],
        'own browser' => ['bindings' => $base['bindings'] + ['headless_chrome' => ['source' => 'own', 'host' => '10.43.1.2', 'port' => '9222', 'url' => 'http://10.43.1.2:9222']]],
        'outside' => ['bindings' => array_map(fn () => ['source' => 'external', 'host' => 'db.example.org'], $base['bindings'])],
        'outside, full' => ['bindings' => array_map(fn () => ['source' => 'external', 'host' => 'db.example.org', 'port' => 1234, 'database' => 'd', 'user' => 'u', 'ssl_mode' => 'disable', 'bucket' => 'b', 'public_url' => 'https://f.example.org', 'region' => 'x', 'db_index' => 3, 'extra' => ['x' => 'y'], 'credentials_secret' => 'cs'], $base['bindings'])],
        'allocated' => ['bindings' => array_map(fn () => ['source' => 'commons', 'database' => 'd1', 'user' => 'u1', 'db_index' => 7, 'bucket' => 'b1', 'index_prefix' => 'p_', 'credentials_secret' => 'login-secret', 'public_url' => 'https://s3.example.com'], $base['bindings'])],
        'sizes' => ['volumeSizes' => ['storage' => '9Gi', 'data' => '7Gi']],
        'line break' => ['inputs' => array_map(fn () => "two\nlines", $inputs) + ['app_name' => "My\nApp: #1", 'logo_url' => 'https://example.com/a.png']],
    ];
    foreach (['mysql', 'mariadb', 'postgres', 'sqlite', 'garage'] as $e) $c["engine $e"] = ['bindings' => array_map(fn () => ['engine' => $e], $base['bindings'])];
    foreach ($spec->inputs as $i) {
        $d = $i['default'] ?? null;
        if (is_bool($d) || ($i['type'] ?? '') === 'toggle') $c["input {$i['key']}"] = ['inputs' => [$i['key'] => ! $d] + $inputs];
        foreach ((array) ($i['options'] ?? []) as $k => $o) { $v = is_array($o) ? ($o['value'] ?? null) : (is_string($k) ? $k : $o); if ($v !== null) $c["input {$i['key']}=$v"] = ['inputs' => [$i['key'] => $v] + $inputs]; }
    }
    $hosts = []; foreach ($spec->hosts as $h) if (isset($h['prefix'])) $hosts[$h['prefix']] = "{$h['prefix']}.given.example"; $c['given hosts'] = ['hosts' => $hosts];
    try {
        $docs = $r->render($spec, new RenderContext(...$base))->documents; $names = []; $lim = [];
        array_walk_recursive($docs, function ($v, $k) use (&$names) { if ($k === 'name' && is_string($v)) $names[$v] = hash('sha256', $v); });
        foreach (PartLimits::parts($docs, $base['instance']) as $k => $p) $lim[$p['id']] = [['memory' => '48Mi'], ['cpu' => '50m'], ['memory' => '4096Mi', 'cpu' => '3000m']][$k % 3];
        $c['logins'] = ['secretChecksums' => $names]; $c['own limits'] = ['partLimits' => $lim + ['gone/app' => ['memory' => '64Mi']]];
    } catch (Throwable) {}
    foreach ($c as $name => $change) {
        $ctx = array_replace($base, $change); $row = ['app' => $slug, 'name' => $name, 'context' => array_filter($ctx, fn ($v) => $v !== []), 'yaml' => null, 'error' => null];
        try { $row['yaml'] = $r->render($spec, new RenderContext(...$ctx))->yaml; } catch (Throwable $e) { $row['error'] = $e->getMessage(); $bad[$e->getMessage()][] = "$slug/$name"; }
        fwrite($f, json_encode($row, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES)."\n"); $n++;
    }
}
echo "$n cases\n"; foreach ($bad as $m => $w) echo count($w)."x $m: ".implode(', ', array_slice($w, 0, 4))."\n";
